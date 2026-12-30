package webhook

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/internal/store"
)

const (
	maxResponseSnippetBytes = 2048
	defaultBatchSize        = 20
)

// Dispatcher delivers durable webhook outbox records with exponential backoff and live re-signing.
type Dispatcher struct {
	store        store.Store
	registry     *provider.Registry
	retryDelays  []time.Duration
	pollInterval time.Duration
	httpClient   *http.Client
	logger       *slog.Logger
	now          func() time.Time
	wakeup       chan struct{}
}

// Config configures the webhook dispatcher.
type Config struct {
	RetryDelays  []time.Duration
	PollInterval time.Duration
	HTTPClient   *http.Client
	Logger       *slog.Logger
	Now          func() time.Time
}

// NewDispatcher creates a new durable webhook dispatcher.
func NewDispatcher(st store.Store, reg *provider.Registry, cfg Config) *Dispatcher {
	delays := cfg.RetryDelays
	if len(delays) == 0 {
		delays = []time.Duration{1 * time.Second, 5 * time.Second, 30 * time.Second, 2 * time.Minute}
	}
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = 1 * time.Second
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Dispatcher{
		store:        st,
		registry:     reg,
		retryDelays:  delays,
		pollInterval: poll,
		httpClient:   hc,
		logger:       logger,
		now:          nowFn,
		wakeup:       make(chan struct{}, 1),
	}
}

// Notify wakes the dispatcher immediately after a new delivery is enqueued.
func (d *Dispatcher) Notify() {
	select {
	case d.wakeup <- struct{}{}:
	default:
	}
}

// Run continuously dispatches due webhooks until ctx is cancelled.
func (d *Dispatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(d.pollInterval)
	defer ticker.Stop()

	for {
		if _, err := d.ProcessDueOnce(ctx); err != nil && ctx.Err() == nil {
			d.logger.Error("webhook dispatch cycle failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-d.wakeup:
		case <-ticker.C:
		}
	}
}

// ProcessDueOnce claims and attempts delivery for one batch of due pending webhooks.
func (d *Dispatcher) ProcessDueOnce(ctx context.Context) (int, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	now := d.now().UTC()
	var claimed []domain.WebhookDelivery
	if err := d.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		claimed, err = tx.ClaimDueDeliveries(ctx, now, defaultBatchSize)
		return err
	}); err != nil {
		return 0, err
	}

	for _, dlv := range claimed {
		if ctx.Err() != nil {
			return len(claimed), ctx.Err()
		}
		d.deliverOne(ctx, dlv)
	}
	return len(claimed), nil
}

func (d *Dispatcher) deliverOne(ctx context.Context, dlv domain.WebhookDelivery) {
	attemptNum := dlv.Attempts + 1
	sendTime := d.now().UTC()

	merchant, err := d.store.GetMerchantByID(ctx, dlv.MerchantID)
	if err != nil {
		d.recordFailure(ctx, dlv, attemptNum, nil, nil, 0, nil, "load merchant: "+err.Error(), sendTime)
		return
	}
	prof, ok := d.registry.Get(dlv.ProviderProfile)
	if !ok {
		d.recordFailure(ctx, dlv, attemptNum, nil, nil, 0, nil, "unknown provider profile: "+dlv.ProviderProfile, sendTime)
		return
	}

	// Sign dynamically at send time so retries and manual replays stay inside consumer maxSkew windows.
	sigHeaders := prof.SignDelivery(merchant, dlv.EventID, dlv.Payload, sendTime, dlv.CorruptSignature)
	reqHeaders := map[string]string{
		"Content-Type": dlv.ContentType,
	}
	if reqHeaders["Content-Type"] == "" {
		reqHeaders["Content-Type"] = "application/json"
	}
	for k, v := range sigHeaders {
		reqHeaders[k] = v
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dlv.TargetURL, bytes.NewReader(dlv.Payload))
	if err != nil {
		d.recordFailure(ctx, dlv, attemptNum, reqHeaders, nil, 0, nil, err.Error(), sendTime)
		return
	}
	for k, v := range reqHeaders {
		req.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := d.httpClient.Do(req)
	latencyMs := time.Since(start).Milliseconds()

	if err != nil {
		d.recordFailure(ctx, dlv, attemptNum, reqHeaders, nil, latencyMs, nil, err.Error(), sendTime)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	snippetBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseSnippetBytes))
	var snippetPtr *string
	if len(snippetBytes) > 0 {
		s := string(snippetBytes)
		snippetPtr = &s
	}
	sc := int32(resp.StatusCode)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		dlv.Attempts = attemptNum
		dlv.Status = domain.DeliveryDelivered
		dlv.LastHTTPStatus = &sc
		dlv.LastError = nil
		if err := d.persistAttemptAndDelivery(ctx, dlv, domain.WebhookAttempt{
			ID:                  domain.NewPrefixedID("att_"),
			DeliveryID:          dlv.ID,
			SessionID:           dlv.SessionID,
			PayoutID:            dlv.PayoutID,
			EventID:             dlv.EventID,
			EventType:           dlv.EventType,
			AttemptNumber:       attemptNum,
			RequestHeaders:      reqHeaders,
			HTTPStatus:          &sc,
			ResponseBodySnippet: snippetPtr,
			LatencyMs:           latencyMs,
			DeliveredAt:         sendTime,
		}); err != nil {
			d.logger.Error("persist successful webhook attempt failed", "delivery_id", dlv.ID, "error", err)
		} else {
			attrs := []any{
				"delivery_id", dlv.ID,
				"event_id", dlv.EventID,
				"event_type", dlv.EventType,
				"attempt", attemptNum,
				"http_status", resp.StatusCode,
			}
			if dlv.SessionID != "" {
				attrs = append(attrs, "session_id", dlv.SessionID)
			}
			if dlv.PayoutID != "" {
				attrs = append(attrs, "payout_id", dlv.PayoutID)
			}
			d.logger.Info("webhook delivered", attrs...)
		}
		return
	}

	errMsg := http.StatusText(resp.StatusCode)
	if errMsg == "" {
		errMsg = "non-2xx response"
	}
	d.recordFailure(ctx, dlv, attemptNum, reqHeaders, &sc, latencyMs, snippetPtr, errMsg, sendTime)
}

func (d *Dispatcher) recordFailure(
	ctx context.Context,
	dlv domain.WebhookDelivery,
	attemptNum int32,
	reqHeaders map[string]string,
	httpStatus *int32,
	latencyMs int64,
	snippet *string,
	errMsg string,
	sendTime time.Time,
) {
	dlv.Attempts = attemptNum
	dlv.LastHTTPStatus = httpStatus
	dlv.LastError = &errMsg

	maxAttempts := dlv.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = int32(len(d.retryDelays) + 1)
	}
	if attemptNum >= maxAttempts {
		dlv.Status = domain.DeliveryDeadLetter
		dlv.NextAttemptAt = sendTime
	} else {
		dlv.Status = domain.DeliveryPending
		delayIdx := int(attemptNum - 1)
		if delayIdx >= len(d.retryDelays) {
			delayIdx = len(d.retryDelays) - 1
		}
		dlv.NextAttemptAt = sendTime.Add(d.retryDelays[delayIdx])
	}

	if err := d.persistAttemptAndDelivery(ctx, dlv, domain.WebhookAttempt{
		ID:                  domain.NewPrefixedID("att_"),
		DeliveryID:          dlv.ID,
		SessionID:           dlv.SessionID,
		PayoutID:            dlv.PayoutID,
		EventID:             dlv.EventID,
		EventType:           dlv.EventType,
		AttemptNumber:       attemptNum,
		RequestHeaders:      reqHeaders,
		HTTPStatus:          httpStatus,
		ResponseBodySnippet: snippet,
		LatencyMs:           latencyMs,
		ErrorMessage:        &errMsg,
		DeliveredAt:         sendTime,
	}); err != nil {
		d.logger.Error("persist failed webhook attempt failed", "delivery_id", dlv.ID, "error", err)
	} else {
		attrs := []any{
			"delivery_id", dlv.ID,
			"event_id", dlv.EventID,
			"attempt", attemptNum,
			"status", dlv.Status,
			"error", errMsg,
		}
		if dlv.SessionID != "" {
			attrs = append(attrs, "session_id", dlv.SessionID)
		}
		if dlv.PayoutID != "" {
			attrs = append(attrs, "payout_id", dlv.PayoutID)
		}
		d.logger.Warn("webhook delivery failed", attrs...)
	}
}

func (d *Dispatcher) persistAttemptAndDelivery(ctx context.Context, dlv domain.WebhookDelivery, att domain.WebhookAttempt) error {
	return d.store.WithTx(ctx, func(tx store.Tx) error {
		if err := tx.InsertWebhookAttempt(ctx, att); err != nil {
			return err
		}
		return tx.UpdateDeliveryResult(ctx, dlv)
	})
}
