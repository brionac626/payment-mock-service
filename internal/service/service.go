package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/internal/provider/standard"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/webhook"
)

const (
	ActionSucceed               = "succeed"
	ActionAuthorize             = "authorize"
	ActionFailInsufficientFunds = "fail_insufficient_funds"
	ActionFail3DS               = "fail_3ds"
	ActionFailCustom            = "fail_custom"
	ActionExpire                = "expire"
	ActionReplayWebhook         = "replay_webhook"
	ActionIssueVirtualAccount   = "issue_virtual_account"
	ActionIssueCVSCode          = "issue_cvs_code"
	ActionCompleteAsyncPayment  = "complete_async_payment"
)

// CreateSessionInput contains parameters for creating a payment session.
type CreateSessionInput struct {
	IdempotencyKey        string
	OrderID               string
	OrderNumber           string
	Amount                domain.Money
	WebhookURL            string
	ReturnURL             string
	ExpiresInSeconds      int
	CaptureMethod         domain.CaptureMethod
	AllowedPaymentMethods []domain.PaymentMethod
	ProviderProfile       string
	Customer              domain.CustomerInfo
	Metadata              map[string]string
	FaultConfig           *domain.FaultConfig
}

// SimulateInput contains parameters for triggering a mock payment action.
type SimulateInput struct {
	Action                 string
	PaymentMethod          domain.PaymentMethod
	FailureCode            string
	FailureReason          string
	DelayMs                int
	CorruptSignature       bool
	DuplicateDeliveryCount int
}

// RefundInput contains parameters for creating a full or partial refund.
type RefundInput struct {
	SessionID       string
	Amount          domain.Money
	Reason          string
	SimulateFailure bool
}

// CreateMerchantInput contains parameters for registering a merchant via Console.
type CreateMerchantInput struct {
	ID                string
	DisplayName       string
	APIKey            string
	WebhookSecret     string
	DefaultWebhookURL string
	DefaultReturnURL  string
	DefaultCurrency   string
	ProviderProfile   string
	Branding          domain.MerchantBranding
	DefaultFault      domain.FaultConfig
}

// CreatedMerchantResponse returns the newly created merchant along with its one-time plaintext credentials.
type CreatedMerchantResponse struct {
	Merchant      domain.Merchant `json:"merchant"`
	APIKey        string          `json:"apiKey"`
	WebhookSecret string          `json:"webhookSecret"`
}

// WebhookAttemptDTO matches OpenAPI v1 WebhookAttempt schema.
type WebhookAttemptDTO struct {
	EventID       string    `json:"eventId"`
	EventType     string    `json:"eventType"`
	AttemptNumber int32     `json:"attemptNumber"`
	HTTPStatus    *int32    `json:"httpStatus"`
	DeliveredAt   time.Time `json:"deliveredAt"`
}

// RefundDTO matches OpenAPI RefundRecord schema.
type RefundDTO struct {
	RefundID  string       `json:"refundId"`
	SessionID string       `json:"sessionId"`
	Status    string       `json:"status"`
	Amount    domain.Money `json:"amount"`
	Reason    string       `json:"reason,omitempty"`
	CreatedAt time.Time    `json:"createdAt"`
}

// SessionDTO matches OpenAPI v1 PaymentSession schema with optional extension fields.
type SessionDTO struct {
	SessionID             string                     `json:"sessionId"`
	MerchantID            string                     `json:"merchantId"`
	ProviderProfile       string                     `json:"providerProfile"`
	OrderID               string                     `json:"orderId"`
	OrderNumber           string                     `json:"orderNumber"`
	Status                string                     `json:"status"`
	Amount                domain.Money               `json:"amount"`
	CapturedAmount        *domain.Money              `json:"capturedAmount,omitempty"`
	RefundedAmount        *domain.Money              `json:"refundedAmount,omitempty"`
	CaptureMethod         string                     `json:"captureMethod"`
	PaymentMethod         string                     `json:"paymentMethod,omitempty"`
	AllowedPaymentMethods []string                   `json:"allowedPaymentMethods"`
	CheckoutURL           string                     `json:"checkoutUrl"`
	ReturnURL             string                     `json:"returnUrl"`
	Customer              *domain.CustomerInfo       `json:"customer,omitempty"`
	Metadata              map[string]string          `json:"metadata,omitempty"`
	PaymentInstruction    *domain.PaymentInstruction `json:"paymentInstruction,omitempty"`
	FailureCode           *string                    `json:"failureCode,omitempty"`
	FailureReason         *string                    `json:"failureReason"`
	Refunds               []RefundDTO                `json:"refunds,omitempty"`
	WebhookAttempts       []WebhookAttemptDTO        `json:"webhookAttempts"`
	ExpiresAt             time.Time                  `json:"expiresAt"`
	CreatedAt             time.Time                  `json:"createdAt"`
}

// SimulateResponse matches OpenAPI SimulatePaymentResponse.
type SimulateResponse struct {
	Session            SessionDTO `json:"session"`
	TriggeredEventType string     `json:"triggeredEventType"`
	RedirectURL        string     `json:"redirectUrl"`
}

// ConsoleSessionDetail includes full refund and delivery/attempt diagnostics for the Console UI.
type ConsoleSessionDetail struct {
	Session    SessionDTO               `json:"session"`
	Deliveries []domain.WebhookDelivery `json:"deliveries"`
	Attempts   []domain.WebhookAttempt  `json:"attempts"`
	Merchant   domain.Merchant          `json:"merchant"`
}

// Service implements the core reusable mock payment domain logic.
type Service struct {
	store         store.Store
	registry      *provider.Registry
	dispatcher    *webhook.Dispatcher
	publicBaseURL string
	maxAttempts   int32
	logger        *slog.Logger
	now           func() time.Time

	bgCtx    context.Context
	bgCancel context.CancelFunc
	wg       sync.WaitGroup
}

// Config configures the core Service.
type Config struct {
	PublicBaseURL string
	MaxAttempts   int32
	Logger        *slog.Logger
	Now           func() time.Time
}

// NewService constructs a Service wired to a Store, Provider Registry, and Webhook Dispatcher.
func NewService(st store.Store, reg *provider.Registry, disp *webhook.Dispatcher, cfg Config) *Service {
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Service{
		store:         st,
		registry:      reg,
		dispatcher:    disp,
		publicBaseURL: strings.TrimRight(cfg.PublicBaseURL, "/"),
		maxAttempts:   maxAttempts,
		logger:        logger,
		now:           nowFn,
		bgCtx:         bgCtx,
		bgCancel:      bgCancel,
	}
}

// Close cancels any scheduled auto-outcome timers and waits for them to exit cleanly.
func (s *Service) Close() {
	s.bgCancel()
	s.wg.Wait()
}

// AuthenticateMerchant resolves an active merchant by constant-time API key comparison.
func (s *Service) AuthenticateMerchant(ctx context.Context, apiKey string) (domain.Merchant, error) {
	if strings.TrimSpace(apiKey) == "" {
		return domain.Merchant{}, Unauthorized("invalid-merchant-api-key", "缺少或錯誤的 X-Merchant-Api-Key")
	}
	m, err := s.store.GetMerchantByAPIKey(ctx, strings.TrimSpace(apiKey))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.Merchant{}, Unauthorized("invalid-merchant-api-key", "缺少或錯誤的 X-Merchant-Api-Key")
		}
		return domain.Merchant{}, err
	}
	return m, nil
}

// CreateSessionFromProvider adapts provider.ServiceFacade requests into CreateSession.
func (s *Service) CreateSessionFromProvider(ctx context.Context, merchant domain.Merchant, cmd provider.CreateSessionCommand) (domain.PaymentSession, string, error) {
	dto, err := s.CreateSession(ctx, merchant, CreateSessionInput{
		IdempotencyKey:        cmd.IdempotencyKey,
		OrderID:               cmd.OrderID,
		OrderNumber:           cmd.OrderNumber,
		Amount:                cmd.Amount,
		WebhookURL:            cmd.WebhookURL,
		ReturnURL:             cmd.ReturnURL,
		ExpiresInSeconds:      cmd.ExpiresInSeconds,
		CaptureMethod:         cmd.CaptureMethod,
		AllowedPaymentMethods: cmd.AllowedPaymentMethods,
		ProviderProfile:       cmd.ProviderProfile,
		Customer:              cmd.Customer,
		Metadata:              cmd.Metadata,
		FaultConfig:           cmd.FaultConfig,
	})
	if err != nil {
		return domain.PaymentSession{}, "", err
	}
	sess, err := s.store.GetSession(ctx, dto.SessionID)
	if err != nil {
		return domain.PaymentSession{}, "", err
	}
	return sess, dto.CheckoutURL, nil
}

// CreateSession validates and persists a new payment session with per-merchant idempotency.
func (s *Service) CreateSession(ctx context.Context, merchant domain.Merchant, input CreateSessionInput) (SessionDTO, error) {
	orderID := strings.TrimSpace(input.OrderID)
	orderNumber := strings.TrimSpace(input.OrderNumber)
	if orderID == "" || orderNumber == "" {
		return SessionDTO{}, ValidationError("orderId 與 orderNumber 為必填欄位")
	}
	currency := strings.ToUpper(strings.TrimSpace(input.Amount.Currency))
	if currency == "" {
		currency = merchant.DefaultCurrency
	}
	if input.Amount.AmountMinor < 0 || len(currency) != 3 {
		return SessionDTO{}, ValidationError("amount 格式不正確")
	}

	webhookURL := strings.TrimSpace(input.WebhookURL)
	if webhookURL == "" {
		webhookURL = merchant.DefaultWebhookURL
	}
	returnURL := strings.TrimSpace(input.ReturnURL)
	if returnURL == "" {
		returnURL = merchant.DefaultReturnURL
	}
	if err := domain.ValidateHTTPURL(webhookURL); err != nil {
		return SessionDTO{}, ValidationError("webhookUrl 不正確：" + err.Error())
	}
	if err := domain.ValidateHTTPURL(returnURL); err != nil {
		return SessionDTO{}, ValidationError("returnUrl 不正確：" + err.Error())
	}

	ttl := input.ExpiresInSeconds
	if ttl == 0 {
		ttl = 900
	}
	if ttl < 60 || ttl > 86400 {
		return SessionDTO{}, ValidationError("expiresInSeconds 必須介於 60 與 86400 之間")
	}

	captureMethod := domain.CaptureMethod(strings.ToLower(strings.TrimSpace(string(input.CaptureMethod))))
	if captureMethod == "" {
		captureMethod = domain.CaptureAutomatic
	}
	if captureMethod != domain.CaptureAutomatic && captureMethod != domain.CaptureManual {
		return SessionDTO{}, ValidationError("captureMethod 必須為 automatic 或 manual")
	}

	allowedMethods, err := domain.NormalizeAllowedPaymentMethods(input.AllowedPaymentMethods)
	if err != nil {
		return SessionDTO{}, ValidationError(err.Error())
	}

	profileName := strings.TrimSpace(input.ProviderProfile)
	if profileName == "" {
		profileName = merchant.ProviderProfile
	}
	if profileName == "" {
		profileName = standard.ProfileName
	}
	if _, ok := s.registry.Get(profileName); !ok {
		return SessionDTO{}, ValidationError(fmt.Sprintf("不支援的 providerProfile：%s", profileName))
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
	candidate := domain.PaymentSession{
		SessionID:             domain.NewPrefixedID("ps_"),
		MerchantID:            merchant.ID,
		ProviderProfile:       profileName,
		IdempotencyKey:        idemKey,
		OrderID:               orderID,
		OrderNumber:           orderNumber,
		Status:                domain.StatusPending,
		AmountMinor:           input.Amount.AmountMinor,
		Currency:              currency,
		CaptureMethod:         captureMethod,
		AllowedPaymentMethods: allowedMethods,
		WebhookURL:            webhookURL,
		ReturnURL:             returnURL,
		Customer:              input.Customer,
		Metadata:              meta,
		FaultConfig:           fault,
		ExpiresAt:             now.Add(time.Duration(ttl) * time.Second),
		CreatedAt:             now,
		UpdatedAt:             now,
	}

	var stored domain.PaymentSession
	var reused bool
	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		if idemKey != "" {
			if existing, err := tx.GetSessionByIdempotencyKey(ctx, merchant.ID, idemKey); err == nil {
				stored = existing
				reused = true
				return nil
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		var err error
		stored, err = tx.CreateSession(ctx, candidate)
		return err
	}); err != nil {
		return SessionDTO{}, err
	}

	if !reused && stored.FaultConfig.AutoOutcome != "" {
		s.scheduleAutoOutcome(stored.SessionID, stored.FaultConfig.AutoOutcome, stored.FaultConfig.AutoOutcomeDelayMs)
	}

	return s.hydrateSessionDTO(ctx, stored)
}

func (s *Service) scheduleAutoOutcome(sessionID, action string, delayMs int) {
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
			if _, err := s.Simulate(s.bgCtx, sessionID, SimulateInput{Action: action}); err != nil {
				s.logger.Warn("auto outcome simulation failed", "session_id", sessionID, "action", action, "error", err)
			}
		}
	}()
}

// GetSession fetches any session by ID (used by checkout UI and console).
func (s *Service) GetSession(ctx context.Context, sessionID string) (SessionDTO, error) {
	sess, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return SessionDTO{}, NotFound("session-not-found", "找不到指定的付款 Session")
		}
		return SessionDTO{}, err
	}
	return s.hydrateSessionDTO(ctx, sess)
}

// GetSessionForMerchant enforces strict tenant isolation (returns 404 on mismatch).
func (s *Service) GetSessionForMerchant(ctx context.Context, merchantID, sessionID string) (SessionDTO, error) {
	sess, err := s.store.GetSession(ctx, sessionID)
	if err != nil || sess.MerchantID != merchantID {
		return SessionDTO{}, NotFound("session-not-found", "找不到指定的付款 Session")
	}
	return s.hydrateSessionDTO(ctx, sess)
}

// GetSessionAndMerchant returns both a session and its owning merchant for branded checkout rendering.
func (s *Service) GetSessionAndMerchant(ctx context.Context, sessionID string) (SessionDTO, domain.Merchant, error) {
	sess, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return SessionDTO{}, domain.Merchant{}, NotFound("session-not-found", "找不到指定的付款 Session")
		}
		return SessionDTO{}, domain.Merchant{}, err
	}
	merchant, err := s.store.GetMerchantByID(ctx, sess.MerchantID)
	if err != nil {
		return SessionDTO{}, domain.Merchant{}, err
	}
	dto, err := s.hydrateSessionDTO(ctx, sess)
	if err != nil {
		return SessionDTO{}, domain.Merchant{}, err
	}
	return dto, merchant, nil
}

// ListSessionsResponse wraps paginated SessionDTO results.
type ListSessionsResponse struct {
	Items      []SessionDTO `json:"items"`
	Page       int          `json:"page"`
	PageSize   int          `json:"pageSize"`
	TotalItems int          `json:"totalItems"`
}

// ListSessions returns paginated sessions matching filter criteria.
func (s *Service) ListSessions(ctx context.Context, filter store.SessionFilter) (ListSessionsResponse, error) {
	page, err := s.store.ListSessions(ctx, filter)
	if err != nil {
		return ListSessionsResponse{}, err
	}
	items := make([]SessionDTO, 0, len(page.Items))
	for _, row := range page.Items {
		dto, err := s.hydrateSessionDTO(ctx, row)
		if err != nil {
			return ListSessionsResponse{}, err
		}
		items = append(items, dto)
	}
	return ListSessionsResponse{
		Items:      items,
		Page:       page.Page,
		PageSize:   page.PageSize,
		TotalItems: page.TotalItems,
	}, nil
}

// GetConsoleSessionDetail loads full inspection telemetry for a session.
func (s *Service) GetConsoleSessionDetail(ctx context.Context, sessionID string) (ConsoleSessionDetail, error) {
	dto, merchant, err := s.GetSessionAndMerchant(ctx, sessionID)
	if err != nil {
		return ConsoleSessionDetail{}, err
	}
	dlvs, err := s.store.ListWebhookDeliveries(ctx, store.DeliveryFilter{SessionID: sessionID, Page: 1, PageSize: 100})
	if err != nil {
		return ConsoleSessionDetail{}, err
	}
	atts, err := s.store.ListWebhookAttemptsBySession(ctx, sessionID)
	if err != nil {
		return ConsoleSessionDetail{}, err
	}
	return ConsoleSessionDetail{
		Session:    dto,
		Deliveries: dlvs.Items,
		Attempts:   atts,
		Merchant:   merchant,
	}, nil
}

// CaptureSession captures a full or partial amount on an AUTHORIZED session.
func (s *Service) CaptureSession(ctx context.Context, merchantID, sessionID string, amount *domain.Money) (SessionDTO, error) {
	now := s.now().UTC()
	var updated domain.PaymentSession
	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		sess, err := tx.GetSessionForUpdate(ctx, sessionID)
		if err != nil || (merchantID != "" && sess.MerchantID != merchantID) {
			return NotFound("session-not-found", "找不到指定的付款 Session")
		}
		if err := domain.ValidateTransition(sess.Status, domain.StatusSucceeded); err != nil || sess.Status != domain.StatusAuthorized {
			return Conflict("session-not-capturable", fmt.Sprintf("目前狀態 %s 無法請款", sess.Status))
		}
		captureMinor := sess.AmountMinor
		if amount != nil {
			if strings.ToUpper(strings.TrimSpace(amount.Currency)) != "" && strings.ToUpper(strings.TrimSpace(amount.Currency)) != sess.Currency {
				return ValidationError("請款幣別必須與交易幣別一致")
			}
			if amount.AmountMinor <= 0 || amount.AmountMinor > sess.AmountMinor {
				return ValidationError("請款金額必須介於 1 與授權金額之間")
			}
			captureMinor = amount.AmountMinor
		}
		merchant, err := tx.GetMerchantByID(ctx, sess.MerchantID)
		if err != nil {
			return err
		}
		evtID := domain.NewPrefixedID("evt_")
		evtType := "payment.captured"
		raw, ct, err := s.buildEventPayload(merchant, domain.CanonicalEvent{
			EventID:       evtID,
			EventType:     evtType,
			SessionID:     sess.SessionID,
			MerchantID:    sess.MerchantID,
			OrderID:       sess.OrderID,
			Amount:        domain.Money{AmountMinor: captureMinor, Currency: sess.Currency},
			PaymentMethod: sess.PaymentMethod,
			Metadata:      sess.Metadata,
			OccurredAt:    now,
		}, sess.ProviderProfile)
		if err != nil {
			return err
		}

		sess.Status = domain.StatusSucceeded
		sess.CapturedAmountMinor = captureMinor
		sess.LastEventID = &evtID
		sess.LastEventType = &evtType
		sess.LastEventPayload = raw
		sess.LastEventContentType = ct
		updated, err = tx.UpdateSession(ctx, sess)
		if err != nil {
			return err
		}
		return s.enqueueDeliveriesTx(ctx, tx, sess, evtID, evtType, raw, ct, sess.FaultConfig, now)
	}); err != nil {
		return SessionDTO{}, err
	}
	s.dispatcher.Notify()
	return s.hydrateSessionDTO(ctx, updated)
}

// VoidSession cancels an AUTHORIZED session before capture.
func (s *Service) VoidSession(ctx context.Context, merchantID, sessionID string) (SessionDTO, error) {
	now := s.now().UTC()
	var updated domain.PaymentSession
	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		sess, err := tx.GetSessionForUpdate(ctx, sessionID)
		if err != nil || (merchantID != "" && sess.MerchantID != merchantID) {
			return NotFound("session-not-found", "找不到指定的付款 Session")
		}
		if err := domain.ValidateTransition(sess.Status, domain.StatusVoided); err != nil {
			return Conflict("session-not-voidable", fmt.Sprintf("目前狀態 %s 無法取消授權", sess.Status))
		}
		merchant, err := tx.GetMerchantByID(ctx, sess.MerchantID)
		if err != nil {
			return err
		}
		evtID := domain.NewPrefixedID("evt_")
		evtType := "payment.voided"
		raw, ct, err := s.buildEventPayload(merchant, domain.CanonicalEvent{
			EventID:       evtID,
			EventType:     evtType,
			SessionID:     sess.SessionID,
			MerchantID:    sess.MerchantID,
			OrderID:       sess.OrderID,
			Amount:        domain.Money{AmountMinor: sess.AmountMinor, Currency: sess.Currency},
			PaymentMethod: sess.PaymentMethod,
			Metadata:      sess.Metadata,
			OccurredAt:    now,
		}, sess.ProviderProfile)
		if err != nil {
			return err
		}
		sess.Status = domain.StatusVoided
		sess.LastEventID = &evtID
		sess.LastEventType = &evtType
		sess.LastEventPayload = raw
		sess.LastEventContentType = ct
		updated, err = tx.UpdateSession(ctx, sess)
		if err != nil {
			return err
		}
		return s.enqueueDeliveriesTx(ctx, tx, sess, evtID, evtType, raw, ct, sess.FaultConfig, now)
	}); err != nil {
		return SessionDTO{}, err
	}
	s.dispatcher.Notify()
	return s.hydrateSessionDTO(ctx, updated)
}

// CreateRefund supports both full and partial refunds with strict balance validation.
func (s *Service) CreateRefund(ctx context.Context, merchantID string, input RefundInput) (RefundDTO, error) {
	sessionID := strings.TrimSpace(input.SessionID)
	reason := strings.TrimSpace(input.Reason)
	if sessionID == "" || reason == "" {
		return RefundDTO{}, ValidationError("sessionId 與 reason 為必填欄位")
	}
	currency := strings.ToUpper(strings.TrimSpace(input.Amount.Currency))
	if input.Amount.AmountMinor <= 0 || len(currency) != 3 {
		return RefundDTO{}, ValidationError("amount 格式不正確，退款金額必須大於 0")
	}

	now := s.now().UTC()
	var rec domain.RefundRecord
	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		sess, err := tx.GetSessionForUpdate(ctx, sessionID)
		if err != nil || (merchantID != "" && sess.MerchantID != merchantID) {
			return NotFound("session-not-found", "找不到指定的付款 Session")
		}
		if !domain.CanRefund(sess.Status) {
			return Conflict("session-not-refundable", fmt.Sprintf("目前狀態 %s 無法發起退款", sess.Status))
		}
		if currency != sess.Currency {
			return ValidationError(fmt.Sprintf("退款幣別 %s 與原交易幣別 %s 不一致", currency, sess.Currency))
		}
		if sess.RefundedAmountMinor+input.Amount.AmountMinor > sess.CapturedAmountMinor {
			remaining := sess.CapturedAmountMinor - sess.RefundedAmountMinor
			return Conflict("refund-exceeds-captured", fmt.Sprintf("退款金額超過剩餘可退金額（剩餘 %d %s）", remaining, sess.Currency))
		}

		merchant, err := tx.GetMerchantByID(ctx, sess.MerchantID)
		if err != nil {
			return err
		}

		refundID := domain.NewPrefixedID("rf_")
		recStatus := domain.RefundSucceeded
		evtType := "refund.succeeded"
		var failCode, failReason *string
		if input.SimulateFailure {
			recStatus = domain.RefundFailed
			evtType = "refund.failed"
			fc := "refund_declined"
			fr := "退款失敗（模擬）"
			failCode = &fc
			failReason = &fr
		}

		rec, err = tx.CreateRefund(ctx, domain.RefundRecord{
			RefundID:    refundID,
			SessionID:   sess.SessionID,
			MerchantID:  sess.MerchantID,
			Status:      recStatus,
			AmountMinor: input.Amount.AmountMinor,
			Currency:    currency,
			Reason:      reason,
			CreatedAt:   now,
		})
		if err != nil {
			return err
		}

		evtID := domain.NewPrefixedID("evt_")
		raw, ct, err := s.buildEventPayload(merchant, domain.CanonicalEvent{
			EventID:       evtID,
			EventType:     evtType,
			SessionID:     sess.SessionID,
			MerchantID:    sess.MerchantID,
			OrderID:       sess.OrderID,
			Amount:        domain.Money{AmountMinor: rec.AmountMinor, Currency: rec.Currency},
			PaymentMethod: sess.PaymentMethod,
			FailureCode:   failCode,
			FailureReason: failReason,
			RefundID:      rec.RefundID,
			Metadata:      sess.Metadata,
			OccurredAt:    now,
		}, sess.ProviderProfile)
		if err != nil {
			return err
		}

		if !input.SimulateFailure {
			sess.RefundedAmountMinor += rec.AmountMinor
			if sess.RefundedAmountMinor >= sess.CapturedAmountMinor {
				sess.Status = domain.StatusRefunded
			} else {
				sess.Status = domain.StatusPartiallyRefunded
			}
		}
		sess.LastEventID = &evtID
		sess.LastEventType = &evtType
		sess.LastEventPayload = raw
		sess.LastEventContentType = ct
		if _, err := tx.UpdateSession(ctx, sess); err != nil {
			return err
		}
		return s.enqueueDeliveriesTx(ctx, tx, sess, evtID, evtType, raw, ct, sess.FaultConfig, now)
	}); err != nil {
		return RefundDTO{}, err
	}

	s.dispatcher.Notify()
	return RefundDTO{
		RefundID:  rec.RefundID,
		SessionID: rec.SessionID,
		Status:    string(rec.Status),
		Amount:    domain.Money{AmountMinor: rec.AmountMinor, Currency: rec.Currency},
		Reason:    rec.Reason,
		CreatedAt: rec.CreatedAt,
	}, nil
}

// Simulate executes a simulated payment action and enqueues signed webhook delivery(ies).
func (s *Service) Simulate(ctx context.Context, sessionID string, input SimulateInput) (SimulateResponse, error) {
	now := s.now().UTC()
	var (
		triggeredEventType string
		returnURL          string
		expiredErr         error
	)

	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		sess, err := tx.GetSessionForUpdate(ctx, sessionID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return NotFound("session-not-found", "找不到指定的付款 Session")
			}
			return err
		}
		returnURL = sess.ReturnURL

		mergedFault := domain.MergeFaultConfig(sess.FaultConfig, domain.FaultConfig{
			WebhookDelayMs:         input.DelayMs,
			CorruptSignature:       input.CorruptSignature,
			DuplicateDeliveryCount: input.DuplicateDeliveryCount,
		})

		if input.Action == ActionReplayWebhook {
			if sess.LastEventID == nil || sess.LastEventType == nil || len(sess.LastEventPayload) == 0 {
				return Conflict("no-previous-event", "此 Session 尚未產生可重送的 Webhook 事件")
			}
			triggeredEventType = *sess.LastEventType
			ct := sess.LastEventContentType
			if ct == "" {
				ct = "application/json"
			}
			return s.enqueueDeliveriesTx(ctx, tx, sess, *sess.LastEventID, triggeredEventType, sess.LastEventPayload, ct, mergedFault, now)
		}

		// Expiry guard for open sessions (except explicit expire simulation).
		if domain.IsOpenForPayment(sess.Status) && input.Action != ActionExpire && !sess.ExpiresAt.After(now) {
			merchant, err := tx.GetMerchantByID(ctx, sess.MerchantID)
			if err != nil {
				return err
			}
			if err := s.expireSessionTx(ctx, tx, merchant, sess, mergedFault, now); err != nil {
				return err
			}
			expiredErr = Conflict("session-expired", "此付款 Session 已逾期，系統已自動標記為 EXPIRED")
			return nil
		}

		merchant, err := tx.GetMerchantByID(ctx, sess.MerchantID)
		if err != nil {
			return err
		}

		var (
			newStatus   domain.SessionStatus
			failCode    *string
			failReason  *string
			instruction *domain.PaymentInstruction
			payMethod   = input.PaymentMethod
		)
		if payMethod == "" {
			payMethod = sess.PaymentMethod
		}

		switch input.Action {
		case ActionSucceed:
			if sess.Status != domain.StatusPending {
				return Conflict("session-already-resolved", fmt.Sprintf("Session 目前狀態為 %s，不可重複模擬新結果（如需測試冪等性請使用 replay_webhook）", sess.Status))
			}
			if payMethod == "" {
				payMethod = domain.MethodCard
			}
			newStatus = domain.StatusSucceeded
			triggeredEventType = "payment.succeeded"
			sess.CapturedAmountMinor = sess.AmountMinor

		case ActionAuthorize:
			if sess.Status != domain.StatusPending {
				return Conflict("session-already-resolved", fmt.Sprintf("Session 目前狀態為 %s，無法進行預授權", sess.Status))
			}
			if payMethod == "" {
				payMethod = domain.MethodCard
			}
			newStatus = domain.StatusAuthorized
			triggeredEventType = "payment.authorized"

		case ActionFailInsufficientFunds:
			if !domain.IsOpenForPayment(sess.Status) {
				return Conflict("session-already-resolved", fmt.Sprintf("Session 目前狀態為 %s，不可重複模擬新結果", sess.Status))
			}
			if payMethod == "" {
				payMethod = domain.MethodCard
			}
			newStatus = domain.StatusFailed
			triggeredEventType = "payment.failed"
			fc := "insufficient_funds"
			fr := "餘額不足（模擬）"
			failCode, failReason = &fc, &fr

		case ActionFail3DS:
			if !domain.IsOpenForPayment(sess.Status) {
				return Conflict("session-already-resolved", fmt.Sprintf("Session 目前狀態為 %s，不可重複模擬新結果", sess.Status))
			}
			if payMethod == "" {
				payMethod = domain.MethodCard
			}
			newStatus = domain.StatusFailed
			triggeredEventType = "payment.failed"
			fc := "3ds_failed"
			fr := "3DS 驗證失敗（模擬）"
			failCode, failReason = &fc, &fr

		case ActionFailCustom:
			if !domain.IsOpenForPayment(sess.Status) {
				return Conflict("session-already-resolved", fmt.Sprintf("Session 目前狀態為 %s，不可重複模擬新結果", sess.Status))
			}
			if payMethod == "" {
				payMethod = domain.MethodCard
			}
			newStatus = domain.StatusFailed
			triggeredEventType = "payment.failed"
			fc := strings.TrimSpace(input.FailureCode)
			if fc == "" {
				fc = "custom_failure"
			}
			fr := strings.TrimSpace(input.FailureReason)
			if fr == "" {
				fr = "自訂模擬失敗"
			}
			failCode, failReason = &fc, &fr

		case ActionExpire:
			if !domain.IsOpenForPayment(sess.Status) && sess.Status != domain.StatusAuthorized {
				return Conflict("session-already-resolved", fmt.Sprintf("Session 目前狀態為 %s，不可標記為逾期", sess.Status))
			}
			newStatus = domain.StatusExpired
			triggeredEventType = "payment.expired"
			fc := "expired"
			fr := "付款連結逾時未付款（模擬）"
			failCode, failReason = &fc, &fr

		case ActionIssueVirtualAccount:
			if sess.Status != domain.StatusPending {
				return Conflict("session-already-resolved", fmt.Sprintf("Session 目前狀態為 %s，無法取號", sess.Status))
			}
			payMethod = domain.MethodATM
			newStatus = domain.StatusAwaitingAction
			triggeredEventType = "payment.pending_action"
			instruction = &domain.PaymentInstruction{
				Type:          "atm",
				BankCode:      "822",
				AccountNumber: randomDigits(16),
				ExpiresAt:     sess.ExpiresAt,
			}

		case ActionIssueCVSCode:
			if sess.Status != domain.StatusPending {
				return Conflict("session-already-resolved", fmt.Sprintf("Session 目前狀態為 %s，無法取碼", sess.Status))
			}
			payMethod = domain.MethodCVS
			newStatus = domain.StatusAwaitingAction
			triggeredEventType = "payment.pending_action"
			instruction = &domain.PaymentInstruction{
				Type:        "cvs",
				PaymentCode: "CVS" + randomDigits(11),
				ExpiresAt:   sess.ExpiresAt,
			}

		case ActionCompleteAsyncPayment:
			if sess.Status != domain.StatusAwaitingAction {
				return Conflict("session-not-awaiting-action", fmt.Sprintf("Session 目前狀態為 %s，非等待繳費狀態", sess.Status))
			}
			newStatus = domain.StatusSucceeded
			triggeredEventType = "payment.succeeded"
			sess.CapturedAmountMinor = sess.AmountMinor

		default:
			return ValidationError("不支援的模擬 action：" + input.Action)
		}

		if err := domain.ValidateTransition(sess.Status, newStatus); err != nil {
			return Conflict("invalid-state-transition", err.Error())
		}

		evtID := domain.NewPrefixedID("evt_")
		raw, ct, err := s.buildEventPayload(merchant, domain.CanonicalEvent{
			EventID:            evtID,
			EventType:          triggeredEventType,
			SessionID:          sess.SessionID,
			MerchantID:         sess.MerchantID,
			OrderID:            sess.OrderID,
			Amount:             domain.Money{AmountMinor: sess.AmountMinor, Currency: sess.Currency},
			PaymentMethod:      payMethod,
			FailureCode:        failCode,
			FailureReason:      failReason,
			Metadata:           sess.Metadata,
			PaymentInstruction: instruction,
			OccurredAt:         now,
		}, sess.ProviderProfile)
		if err != nil {
			return err
		}

		sess.Status = newStatus
		sess.PaymentMethod = payMethod
		if instruction != nil {
			sess.PaymentInstruction = instruction
		}
		sess.FailureCode = failCode
		sess.FailureReason = failReason
		sess.LastEventID = &evtID
		sess.LastEventType = &triggeredEventType
		sess.LastEventPayload = raw
		sess.LastEventContentType = ct
		if _, err := tx.UpdateSession(ctx, sess); err != nil {
			return err
		}
		return s.enqueueDeliveriesTx(ctx, tx, sess, evtID, triggeredEventType, raw, ct, mergedFault, now)
	}); err != nil {
		return SimulateResponse{}, err
	}

	s.dispatcher.Notify()
	if expiredErr != nil {
		return SimulateResponse{}, expiredErr
	}

	updated, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return SimulateResponse{}, err
	}
	return SimulateResponse{
		Session:            updated,
		TriggeredEventType: triggeredEventType,
		RedirectURL:        returnURL,
	}, nil
}

// SweepExpiredSessions finds overdue open sessions, marks them EXPIRED, and enqueues payment.expired webhooks.
func (s *Service) SweepExpiredSessions(ctx context.Context, batchSize int) (int, error) {
	now := s.now().UTC()
	count := 0
	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		expired, err := tx.ListExpiredSessionsForUpdate(ctx, now, batchSize)
		if err != nil {
			return err
		}
		for _, sess := range expired {
			merchant, err := tx.GetMerchantByID(ctx, sess.MerchantID)
			if err != nil {
				return err
			}
			if err := s.expireSessionTx(ctx, tx, merchant, sess, sess.FaultConfig, now); err != nil {
				return err
			}
			count++
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if count > 0 {
		s.dispatcher.Notify()
	}
	return count, nil
}

// RunExpirySweeper runs SweepExpiredSessions on an interval until ctx is cancelled.
func (s *Service) RunExpirySweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if n, err := s.SweepExpiredSessions(ctx, 20); err != nil && ctx.Err() == nil {
				s.logger.Error("expiry sweep failed", "error", err)
			} else if n > 0 {
				s.logger.Info("expired overdue payment sessions", "count", n)
			}
		}
	}
}

// ReplayDelivery enqueues a fresh pending delivery cloning a historical webhook delivery.
func (s *Service) ReplayDelivery(ctx context.Context, deliveryID string) (domain.WebhookDelivery, error) {
	orig, err := s.store.GetWebhookDelivery(ctx, deliveryID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.WebhookDelivery{}, NotFound("delivery-not-found", "找不到指定的 Webhook 投遞紀錄")
		}
		return domain.WebhookDelivery{}, err
	}
	now := s.now().UTC()
	cloned := domain.WebhookDelivery{
		ID:               domain.NewPrefixedID("dlv_"),
		SessionID:        orig.SessionID,
		PayoutID:         orig.PayoutID,
		MerchantID:       orig.MerchantID,
		ProviderProfile:  orig.ProviderProfile,
		EventID:          orig.EventID,
		EventType:        orig.EventType,
		TargetURL:        orig.TargetURL,
		ContentType:      orig.ContentType,
		Payload:          orig.Payload,
		CorruptSignature: false,
		Status:           domain.DeliveryPending,
		MaxAttempts:      s.maxAttempts,
		NextAttemptAt:    now,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := s.store.WithTx(ctx, func(tx store.Tx) error {
		var err error
		cloned, err = tx.EnqueueWebhookDelivery(ctx, cloned)
		return err
	}); err != nil {
		return domain.WebhookDelivery{}, err
	}
	s.dispatcher.Notify()
	return cloned, nil
}

// ListDeliveries lists durable webhook outbox items for Console inspection.
func (s *Service) ListDeliveries(ctx context.Context, filter store.DeliveryFilter) (store.DeliveryPage, error) {
	return s.store.ListWebhookDeliveries(ctx, filter)
}

// ListDeliveryAttempts returns all HTTP attempts for a specific delivery.
func (s *Service) ListDeliveryAttempts(ctx context.Context, deliveryID string) ([]domain.WebhookAttempt, error) {
	return s.store.ListWebhookAttemptsByDelivery(ctx, deliveryID)
}

// ListMerchants lists configured tenants without exposing secrets.
func (s *Service) ListMerchants(ctx context.Context) ([]domain.Merchant, error) {
	return s.store.ListMerchants(ctx)
}

// CreateMerchant validates and registers a new demo tenant at runtime.
func (s *Service) CreateMerchant(ctx context.Context, input CreateMerchantInput) (CreatedMerchantResponse, error) {
	id := strings.TrimSpace(input.ID)
	if id == "" {
		return CreatedMerchantResponse{}, ValidationError("merchant id 為必填欄位")
	}
	displayName := strings.TrimSpace(input.DisplayName)
	if displayName == "" {
		displayName = id
	}
	apiKey := strings.TrimSpace(input.APIKey)
	if apiKey == "" {
		apiKey = "mk_" + randomHex(16)
	}
	secret := strings.TrimSpace(input.WebhookSecret)
	if secret == "" {
		secret = "whsec_" + randomHex(18)
	}
	if input.DefaultWebhookURL != "" {
		if err := domain.ValidateHTTPURL(input.DefaultWebhookURL); err != nil {
			return CreatedMerchantResponse{}, ValidationError("defaultWebhookUrl 不正確：" + err.Error())
		}
	}
	if input.DefaultReturnURL != "" {
		if err := domain.ValidateHTTPURL(input.DefaultReturnURL); err != nil {
			return CreatedMerchantResponse{}, ValidationError("defaultReturnUrl 不正確：" + err.Error())
		}
	}
	if err := domain.ValidateHexColor(input.Branding.AccentColor); err != nil {
		return CreatedMerchantResponse{}, ValidationError("branding.accentColor 不正確：" + err.Error())
	}
	if input.Branding.LogoURL != "" {
		if err := domain.ValidateHTTPURL(input.Branding.LogoURL); err != nil {
			return CreatedMerchantResponse{}, ValidationError("branding.logoUrl 不正確：" + err.Error())
		}
	}
	currency := strings.ToUpper(strings.TrimSpace(input.DefaultCurrency))
	if currency == "" {
		currency = "TWD"
	}
	if len(currency) != 3 {
		return CreatedMerchantResponse{}, ValidationError("defaultCurrency 必須為 3 碼 ISO 代碼")
	}
	profileName := strings.TrimSpace(input.ProviderProfile)
	if profileName == "" {
		profileName = standard.ProfileName
	}
	if _, ok := s.registry.Get(profileName); !ok {
		return CreatedMerchantResponse{}, ValidationError("不支援的 providerProfile：" + profileName)
	}
	branding := input.Branding
	if branding.DisplayName == "" {
		branding.DisplayName = displayName
	}
	if branding.AccentColor == "" {
		branding.AccentColor = "#0e7490"
	}
	fault := input.DefaultFault
	if fault.DuplicateDeliveryCount < 1 {
		fault.DuplicateDeliveryCount = 1
	}

	m := domain.Merchant{
		ID:                id,
		DisplayName:       displayName,
		APIKey:            apiKey,
		WebhookSecret:     secret,
		DefaultWebhookURL: strings.TrimSpace(input.DefaultWebhookURL),
		DefaultReturnURL:  strings.TrimSpace(input.DefaultReturnURL),
		DefaultCurrency:   currency,
		ProviderProfile:   profileName,
		Branding:          branding,
		DefaultFault:      fault,
		IsActive:          true,
	}
	if err := s.store.UpsertMerchant(ctx, m); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return CreatedMerchantResponse{}, Conflict("merchant-apikey-conflict", "API Key 已被其他商戶使用")
		}
		return CreatedMerchantResponse{}, err
	}
	return CreatedMerchantResponse{
		Merchant:      m,
		APIKey:        apiKey,
		WebhookSecret: secret,
	}, nil
}

// GetOverview returns high-level stats for the Developer Console.
func (s *Service) GetOverview(ctx context.Context) (store.OverviewStats, error) {
	return s.store.GetOverviewStats(ctx)
}

// ProviderNames lists all registered provider profile names.
func (s *Service) ProviderNames() []string {
	return s.registry.Names()
}

// DriverName returns the active storage driver name.
func (s *Service) DriverName() string {
	return s.store.DriverName()
}

func (s *Service) expireSessionTx(ctx context.Context, tx store.Tx, merchant domain.Merchant, sess domain.PaymentSession, fault domain.FaultConfig, now time.Time) error {
	evtID := domain.NewPrefixedID("evt_")
	evtType := "payment.expired"
	fc := "expired"
	fr := "付款連結逾時未付款（模擬）"
	raw, ct, err := s.buildEventPayload(merchant, domain.CanonicalEvent{
		EventID:       evtID,
		EventType:     evtType,
		SessionID:     sess.SessionID,
		MerchantID:    sess.MerchantID,
		OrderID:       sess.OrderID,
		Amount:        domain.Money{AmountMinor: sess.AmountMinor, Currency: sess.Currency},
		PaymentMethod: sess.PaymentMethod,
		FailureCode:   &fc,
		FailureReason: &fr,
		Metadata:      sess.Metadata,
		OccurredAt:    now,
	}, sess.ProviderProfile)
	if err != nil {
		return err
	}
	sess.Status = domain.StatusExpired
	sess.FailureCode = &fc
	sess.FailureReason = &fr
	sess.LastEventID = &evtID
	sess.LastEventType = &evtType
	sess.LastEventPayload = raw
	sess.LastEventContentType = ct
	if _, err := tx.UpdateSession(ctx, sess); err != nil {
		return err
	}
	return s.enqueueDeliveriesTx(ctx, tx, sess, evtID, evtType, raw, ct, fault, now)
}

func (s *Service) buildEventPayload(merchant domain.Merchant, event domain.CanonicalEvent, profileName string) ([]byte, string, error) {
	prof, ok := s.registry.Get(profileName)
	if !ok {
		return nil, "", fmt.Errorf("unknown provider profile %q", profileName)
	}
	return prof.BuildWebhookBody(merchant, event)
}

func (s *Service) enqueueDeliveriesTx(
	ctx context.Context,
	tx store.Tx,
	sess domain.PaymentSession,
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
			SessionID:        sess.SessionID,
			MerchantID:       sess.MerchantID,
			ProviderProfile:  sess.ProviderProfile,
			EventID:          eventID,
			EventType:        eventType,
			TargetURL:        sess.WebhookURL,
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

func (s *Service) hydrateSessionDTO(ctx context.Context, row domain.PaymentSession) (SessionDTO, error) {
	attemptRows, err := s.store.ListWebhookAttemptsBySession(ctx, row.SessionID)
	if err != nil {
		return SessionDTO{}, err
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
	refundRows, err := s.store.ListRefundsBySession(ctx, row.SessionID)
	if err != nil {
		return SessionDTO{}, err
	}
	refunds := make([]RefundDTO, 0, len(refundRows))
	for _, r := range refundRows {
		refunds = append(refunds, RefundDTO{
			RefundID:  r.RefundID,
			SessionID: r.SessionID,
			Status:    string(r.Status),
			Amount:    domain.Money{AmountMinor: r.AmountMinor, Currency: r.Currency},
			Reason:    r.Reason,
			CreatedAt: r.CreatedAt,
		})
	}

	allowed := make([]string, 0, len(row.AllowedPaymentMethods))
	for _, m := range row.AllowedPaymentMethods {
		allowed = append(allowed, string(m))
	}
	var cust *domain.CustomerInfo
	if row.Customer.Name != "" || row.Customer.Email != "" || row.Customer.Phone != "" {
		c := row.Customer
		cust = &c
	}
	var meta map[string]string
	if len(row.Metadata) > 0 {
		meta = row.Metadata
	}
	captured := domain.Money{AmountMinor: row.CapturedAmountMinor, Currency: row.Currency}
	refunded := domain.Money{AmountMinor: row.RefundedAmountMinor, Currency: row.Currency}

	return SessionDTO{
		SessionID:             row.SessionID,
		MerchantID:            row.MerchantID,
		ProviderProfile:       row.ProviderProfile,
		OrderID:               row.OrderID,
		OrderNumber:           row.OrderNumber,
		Status:                string(row.Status),
		Amount:                domain.Money{AmountMinor: row.AmountMinor, Currency: row.Currency},
		CapturedAmount:        &captured,
		RefundedAmount:        &refunded,
		CaptureMethod:         string(row.CaptureMethod),
		PaymentMethod:         string(row.PaymentMethod),
		AllowedPaymentMethods: allowed,
		CheckoutURL:           fmt.Sprintf("%s/checkout/%s", s.publicBaseURL, row.SessionID),
		ReturnURL:             row.ReturnURL,
		Customer:              cust,
		Metadata:              meta,
		PaymentInstruction:    row.PaymentInstruction,
		FailureCode:           row.FailureCode,
		FailureReason:         row.FailureReason,
		Refunds:               refunds,
		WebhookAttempts:       attempts,
		ExpiresAt:             row.ExpiresAt,
		CreatedAt:             row.CreatedAt,
	}, nil
}

func randomDigits(n int) string {
	var b strings.Builder
	b.Grow(n)
	ten := big.NewInt(10)
	for range n {
		v, err := rand.Int(rand.Reader, ten)
		if err != nil {
			b.WriteByte('0')
			continue
		}
		b.WriteByte(byte('0' + v.Int64()))
	}
	return b.String()
}

func randomHex(byteLen int) string {
	buf := make([]byte, byteLen)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// HTTPStatus returns the HTTP status code for AppError or 500 fallback.
func HTTPStatus(err error) int {
	var appErr *AppError
	if errors.As(err, &appErr) {
		return appErr.Status
	}
	return http.StatusInternalServerError
}
