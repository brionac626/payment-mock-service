package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider/standard"
	"github.com/brionac626/payment-mock-service/internal/store"
)

const (
	PayoutActionProcess       = "process"
	PayoutActionSucceed       = "succeed"
	PayoutActionFail          = "fail"
	PayoutActionReplayWebhook = "replay_webhook"
)

// CreatePayoutInput contains parameters for creating an outbound payout (withdrawal).
type CreatePayoutInput struct {
	IdempotencyKey  string
	ReferenceID     string
	OrderNumber     string
	Amount          domain.Money
	Destination     domain.PayoutDestination
	WebhookURL      string
	ProviderProfile string
	Metadata        map[string]string
	FaultConfig     *domain.FaultConfig
}

// SimulatePayoutInput contains parameters for transitioning a payout and triggering webhook delivery.
type SimulatePayoutInput struct {
	Action                 string
	FailureCode            string
	FailureReason          string
	DelayMs                int
	CorruptSignature       bool
	DuplicateDeliveryCount int
}

// PayoutDTO matches OpenAPI Payout schema.
type PayoutDTO struct {
	PayoutID        string                   `json:"payoutId"`
	MerchantID      string                   `json:"merchantId"`
	ProviderProfile string                   `json:"providerProfile"`
	ReferenceID     string                   `json:"referenceId"`
	OrderNumber     string                   `json:"orderNumber"`
	Status          string                   `json:"status"`
	Amount          domain.Money             `json:"amount"`
	Destination     domain.PayoutDestination `json:"destination"`
	FailureCode     *string                  `json:"failureCode"`
	FailureReason   *string                  `json:"failureReason"`
	Metadata        map[string]string        `json:"metadata,omitempty"`
	WebhookAttempts []WebhookAttemptDTO      `json:"webhookAttempts"`
	CreatedAt       time.Time                `json:"createdAt"`
	UpdatedAt       time.Time                `json:"updatedAt"`
}

// ListPayoutsResponse wraps paginated PayoutDTO results.
type ListPayoutsResponse struct {
	Items      []PayoutDTO `json:"items"`
	Page       int         `json:"page"`
	PageSize   int         `json:"pageSize"`
	TotalItems int         `json:"totalItems"`
}

// SimulatePayoutResponse matches OpenAPI SimulatePayoutResponse schema.
type SimulatePayoutResponse struct {
	Payout             PayoutDTO `json:"payout"`
	TriggeredEventType string    `json:"triggeredEventType"`
}

// ConsolePayoutDetail includes full delivery and attempt diagnostics for the Console UI.
type ConsolePayoutDetail struct {
	Payout     PayoutDTO                `json:"payout"`
	Deliveries []domain.WebhookDelivery `json:"deliveries"`
	Attempts   []domain.WebhookAttempt  `json:"attempts"`
	Merchant   domain.Merchant          `json:"merchant"`
}

// CreatePayout validates and persists a new payout with per-merchant idempotency.
func (s *Service) CreatePayout(ctx context.Context, merchant domain.Merchant, input CreatePayoutInput) (PayoutDTO, error) {
	refID := strings.TrimSpace(input.ReferenceID)
	orderNumber := strings.TrimSpace(input.OrderNumber)
	if refID == "" || orderNumber == "" {
		return PayoutDTO{}, ValidationError("referenceId 與 orderNumber 為必填欄位")
	}

	currency := strings.ToUpper(strings.TrimSpace(input.Amount.Currency))
	if currency == "" {
		currency = merchant.DefaultCurrency
	}
	if input.Amount.AmountMinor <= 0 || len(currency) != 3 {
		return PayoutDTO{}, ValidationError("amount 格式不正確，出金金額必須大於 0")
	}

	destLabel := strings.TrimSpace(input.Destination.Label)
	if destLabel == "" {
		return PayoutDTO{}, ValidationError("destination.label 為必填欄位")
	}
	destType := strings.TrimSpace(input.Destination.Type)
	if destType == "" {
		destType = "bank_account"
	}

	webhookURL := strings.TrimSpace(input.WebhookURL)
	if webhookURL == "" {
		webhookURL = merchant.DefaultWebhookURL
	}
	if err := domain.ValidateHTTPURL(webhookURL); err != nil {
		return PayoutDTO{}, ValidationError("webhookUrl 不正確：" + err.Error())
	}

	profileName := strings.TrimSpace(input.ProviderProfile)
	if profileName == "" {
		profileName = merchant.ProviderProfile
	}
	if profileName == "" {
		profileName = standard.ProfileName
	}
	if _, ok := s.registry.Get(profileName); !ok {
		return PayoutDTO{}, ValidationError(fmt.Sprintf("不支援的 providerProfile：%s", profileName))
	}

	fault := merchant.DefaultFault
	if input.FaultConfig != nil {
		fault = domain.MergeFaultConfig(fault, *input.FaultConfig)
	} else if fault.DuplicateDeliveryCount < 1 {
		fault.DuplicateDeliveryCount = 1
	}

	meta := map[string]string{}
	for k, v := range input.Metadata {
		meta[k] = v
	}

	now := s.now().UTC()
	idemKey := strings.TrimSpace(input.IdempotencyKey)
	candidate := domain.Payout{
		PayoutID:        domain.NewPrefixedID("po_"),
		MerchantID:      merchant.ID,
		ProviderProfile: profileName,
		IdempotencyKey:  idemKey,
		ReferenceID:     refID,
		OrderNumber:     orderNumber,
		Status:          domain.PayoutPending,
		AmountMinor:     input.Amount.AmountMinor,
		Currency:        currency,
		Destination:     domain.PayoutDestination{Type: destType, Label: destLabel},
		WebhookURL:      webhookURL,
		Metadata:        meta,
		FaultConfig:     fault,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	var stored domain.Payout
	var reused bool
	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		if idemKey != "" {
			if existing, err := tx.GetPayoutByIdempotencyKey(ctx, merchant.ID, idemKey); err == nil {
				stored = existing
				reused = true
				return nil
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		var err error
		stored, err = tx.CreatePayout(ctx, candidate)
		return err
	}); err != nil {
		return PayoutDTO{}, err
	}

	if !reused && stored.FaultConfig.AutoOutcome != "" {
		s.schedulePayoutAutoOutcome(stored.PayoutID, stored.FaultConfig.AutoOutcome, stored.FaultConfig.AutoOutcomeDelayMs)
	}

	return s.hydratePayoutDTO(ctx, stored)
}

func (s *Service) schedulePayoutAutoOutcome(payoutID, outcome string, delayMs int) {
	action := normalizePayoutAction(outcome)
	if action == "" || action == PayoutActionReplayWebhook {
		s.logger.Warn("ignored unsupported payout autoOutcome", "payout_id", payoutID, "auto_outcome", outcome)
		return
	}
	if delayMs < 0 {
		delayMs = 0
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		timer := time.NewTimer(time.Duration(delayMs) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-s.bgCtx.Done():
			return
		case <-timer.C:
			if _, err := s.SimulatePayout(s.bgCtx, payoutID, SimulatePayoutInput{Action: action}); err != nil {
				s.logger.Warn("payout auto outcome simulation failed", "payout_id", payoutID, "action", action, "error", err)
			}
		}
	}()
}

// GetPayout fetches any payout by ID (used by simulator and console).
func (s *Service) GetPayout(ctx context.Context, payoutID string) (PayoutDTO, error) {
	p, err := s.store.GetPayout(ctx, payoutID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return PayoutDTO{}, NotFound("payout-not-found", "找不到指定的出金單 Payout")
		}
		return PayoutDTO{}, err
	}
	return s.hydratePayoutDTO(ctx, p)
}

// GetPayoutForMerchant enforces strict tenant isolation (returns 404 on mismatch).
func (s *Service) GetPayoutForMerchant(ctx context.Context, merchantID, payoutID string) (PayoutDTO, error) {
	p, err := s.store.GetPayout(ctx, payoutID)
	if err != nil || p.MerchantID != merchantID {
		return PayoutDTO{}, NotFound("payout-not-found", "找不到指定的出金單 Payout")
	}
	return s.hydratePayoutDTO(ctx, p)
}

// ListPayouts returns paginated payouts matching filter criteria.
func (s *Service) ListPayouts(ctx context.Context, filter store.PayoutFilter) (ListPayoutsResponse, error) {
	page, err := s.store.ListPayouts(ctx, filter)
	if err != nil {
		return ListPayoutsResponse{}, err
	}
	items := make([]PayoutDTO, 0, len(page.Items))
	for _, row := range page.Items {
		dto, err := s.hydratePayoutDTO(ctx, row)
		if err != nil {
			return ListPayoutsResponse{}, err
		}
		items = append(items, dto)
	}
	return ListPayoutsResponse{
		Items:      items,
		Page:       page.Page,
		PageSize:   page.PageSize,
		TotalItems: page.TotalItems,
	}, nil
}

// GetConsolePayoutDetail loads full delivery and attempt diagnostics for a payout.
func (s *Service) GetConsolePayoutDetail(ctx context.Context, payoutID string) (ConsolePayoutDetail, error) {
	p, err := s.store.GetPayout(ctx, payoutID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ConsolePayoutDetail{}, NotFound("payout-not-found", "找不到指定的出金單 Payout")
		}
		return ConsolePayoutDetail{}, err
	}
	merchant, err := s.store.GetMerchantByID(ctx, p.MerchantID)
	if err != nil {
		return ConsolePayoutDetail{}, err
	}
	dto, err := s.hydratePayoutDTO(ctx, p)
	if err != nil {
		return ConsolePayoutDetail{}, err
	}
	dlvs, err := s.store.ListWebhookDeliveries(ctx, store.DeliveryFilter{PayoutID: payoutID, Page: 1, PageSize: 100})
	if err != nil {
		return ConsolePayoutDetail{}, err
	}
	atts, err := s.store.ListWebhookAttemptsByPayout(ctx, payoutID)
	if err != nil {
		return ConsolePayoutDetail{}, err
	}
	return ConsolePayoutDetail{
		Payout:     dto,
		Deliveries: dlvs.Items,
		Attempts:   atts,
		Merchant:   merchant,
	}, nil
}

// SimulatePayout executes a simulated payout transition and enqueues signed webhook delivery(ies).
func (s *Service) SimulatePayout(ctx context.Context, payoutID string, input SimulatePayoutInput) (SimulatePayoutResponse, error) {
	now := s.now().UTC()
	var triggeredEventType string
	action := normalizePayoutAction(input.Action)

	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		p, err := tx.GetPayoutForUpdate(ctx, payoutID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return NotFound("payout-not-found", "找不到指定的出金單 Payout")
			}
			return err
		}

		mergedFault := domain.MergeFaultConfig(p.FaultConfig, domain.FaultConfig{
			WebhookDelayMs:         input.DelayMs,
			CorruptSignature:       input.CorruptSignature,
			DuplicateDeliveryCount: input.DuplicateDeliveryCount,
		})

		if action == PayoutActionReplayWebhook {
			if p.LastEventID == nil || p.LastEventType == nil || len(p.LastEventPayload) == 0 {
				return Conflict("no-previous-event", "此 Payout 尚未產生可重送的 Webhook 事件")
			}
			triggeredEventType = *p.LastEventType
			ct := p.LastEventContentType
			if ct == "" {
				ct = "application/json"
			}
			return s.enqueuePayoutDeliveriesTx(ctx, tx, p, *p.LastEventID, triggeredEventType, p.LastEventPayload, ct, mergedFault, now)
		}

		merchant, err := tx.GetMerchantByID(ctx, p.MerchantID)
		if err != nil {
			return err
		}

		var (
			newStatus  domain.PayoutStatus
			failCode   *string
			failReason *string
		)

		switch action {
		case PayoutActionProcess:
			newStatus = domain.PayoutProcessing
			triggeredEventType = "payout.processing"
		case PayoutActionSucceed:
			newStatus = domain.PayoutSucceeded
			triggeredEventType = "payout.succeeded"
		case PayoutActionFail:
			newStatus = domain.PayoutFailed
			triggeredEventType = "payout.failed"
			fc := strings.TrimSpace(input.FailureCode)
			if fc == "" {
				fc = "payout_rejected"
			}
			fr := strings.TrimSpace(input.FailureReason)
			if fr == "" {
				fr = "出金撥款失敗（模擬）"
			}
			failCode, failReason = &fc, &fr
		default:
			return ValidationError("不支援的 payout 模擬 action：" + input.Action)
		}

		if err := domain.ValidatePayoutTransition(p.Status, newStatus); err != nil {
			return Conflict("invalid-payout-transition", err.Error())
		}

		destCopy := p.Destination
		evtID := domain.NewPrefixedID("evt_")
		raw, ct, err := s.buildEventPayload(merchant, domain.CanonicalEvent{
			EventID:       evtID,
			EventType:     triggeredEventType,
			PayoutID:      p.PayoutID,
			ReferenceID:   p.ReferenceID,
			OrderNumber:   p.OrderNumber,
			Destination:   &destCopy,
			MerchantID:    p.MerchantID,
			Amount:        domain.Money{AmountMinor: p.AmountMinor, Currency: p.Currency},
			FailureCode:   failCode,
			FailureReason: failReason,
			Metadata:      p.Metadata,
			OccurredAt:    now,
		}, p.ProviderProfile)
		if err != nil {
			return err
		}

		p.Status = newStatus
		p.FailureCode = failCode
		p.FailureReason = failReason
		p.LastEventID = &evtID
		p.LastEventType = &triggeredEventType
		p.LastEventPayload = raw
		p.LastEventContentType = ct
		if _, err := tx.UpdatePayout(ctx, p); err != nil {
			return err
		}
		return s.enqueuePayoutDeliveriesTx(ctx, tx, p, evtID, triggeredEventType, raw, ct, mergedFault, now)
	}); err != nil {
		return SimulatePayoutResponse{}, err
	}

	s.dispatcher.Notify()
	updated, err := s.GetPayout(ctx, payoutID)
	if err != nil {
		return SimulatePayoutResponse{}, err
	}
	return SimulatePayoutResponse{
		Payout:             updated,
		TriggeredEventType: triggeredEventType,
	}, nil
}

func (s *Service) enqueuePayoutDeliveriesTx(
	ctx context.Context,
	tx store.Tx,
	p domain.Payout,
	eventID, eventType string,
	rawPayload []byte,
	contentType string,
	fault domain.FaultConfig,
	now time.Time,
) error {
	count := fault.DuplicateDeliveryCount
	if count < 1 {
		count = 1
	}
	if count > 5 {
		count = 5
	}
	nextAt := now
	if fault.WebhookDelayMs > 0 {
		nextAt = now.Add(time.Duration(fault.WebhookDelayMs) * time.Millisecond)
	}
	for range count {
		if _, err := tx.EnqueueWebhookDelivery(ctx, domain.WebhookDelivery{
			ID:               domain.NewPrefixedID("dlv_"),
			PayoutID:         p.PayoutID,
			MerchantID:       p.MerchantID,
			ProviderProfile:  p.ProviderProfile,
			EventID:          eventID,
			EventType:        eventType,
			TargetURL:        p.WebhookURL,
			ContentType:      contentType,
			Payload:          rawPayload,
			CorruptSignature: fault.CorruptSignature,
			Status:           domain.DeliveryPending,
			MaxAttempts:      s.maxAttempts,
			NextAttemptAt:    nextAt,
			CreatedAt:        now,
			UpdatedAt:        now,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) hydratePayoutDTO(ctx context.Context, row domain.Payout) (PayoutDTO, error) {
	attemptRows, err := s.store.ListWebhookAttemptsByPayout(ctx, row.PayoutID)
	if err != nil {
		return PayoutDTO{}, err
	}
	attempts := make([]WebhookAttemptDTO, 0, len(attemptRows))
	for _, a := range attemptRows {
		attempts = append(attempts, WebhookAttemptDTO{
			EventID:       a.EventID,
			EventType:     a.EventType,
			AttemptNumber: a.AttemptNumber,
			HTTPStatus:    a.HTTPStatus,
			DeliveredAt:   a.DeliveredAt,
		})
	}
	var meta map[string]string
	if len(row.Metadata) > 0 {
		meta = row.Metadata
	}
	return PayoutDTO{
		PayoutID:        row.PayoutID,
		MerchantID:      row.MerchantID,
		ProviderProfile: row.ProviderProfile,
		ReferenceID:     row.ReferenceID,
		OrderNumber:     row.OrderNumber,
		Status:          string(row.Status),
		Amount:          domain.Money{AmountMinor: row.AmountMinor, Currency: row.Currency},
		Destination:     row.Destination,
		FailureCode:     row.FailureCode,
		FailureReason:   row.FailureReason,
		Metadata:        meta,
		WebhookAttempts: attempts,
		CreatedAt:       row.CreatedAt,
		UpdatedAt:       row.UpdatedAt,
	}, nil
}

func normalizePayoutAction(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "process", "processing":
		return PayoutActionProcess
	case "succeed", "succeeded":
		return PayoutActionSucceed
	case "fail", "failed":
		return PayoutActionFail
	case "replay_webhook":
		return PayoutActionReplayWebhook
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}
