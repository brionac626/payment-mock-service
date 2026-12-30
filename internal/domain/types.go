package domain

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

// SessionStatus represents the lifecycle state of a mock payment session.
type SessionStatus string

const (
	StatusPending           SessionStatus = "PENDING"
	StatusAwaitingAction    SessionStatus = "AWAITING_ACTION"
	StatusAuthorized        SessionStatus = "AUTHORIZED"
	StatusSucceeded         SessionStatus = "SUCCEEDED"
	StatusPartiallyRefunded SessionStatus = "PARTIALLY_REFUNDED"
	StatusRefunded          SessionStatus = "REFUNDED"
	StatusFailed            SessionStatus = "FAILED"
	StatusExpired           SessionStatus = "EXPIRED"
	StatusVoided            SessionStatus = "VOIDED"
)

// CaptureMethod defines whether funds are captured immediately or manually.
type CaptureMethod string

const (
	CaptureAutomatic CaptureMethod = "automatic"
	CaptureManual    CaptureMethod = "manual"
)

// PaymentMethod represents supported mock payment rails.
type PaymentMethod string

const (
	MethodCard   PaymentMethod = "card"
	MethodATM    PaymentMethod = "atm"
	MethodCVS    PaymentMethod = "cvs"
	MethodWallet PaymentMethod = "wallet"
)

// RefundStatus represents the state of a refund record.
type RefundStatus string

const (
	RefundPending   RefundStatus = "PENDING"
	RefundSucceeded RefundStatus = "SUCCEEDED"
	RefundFailed    RefundStatus = "FAILED"
)

// DeliveryStatus represents the durable webhook outbox delivery state.
type DeliveryStatus string

const (
	DeliveryPending    DeliveryStatus = "PENDING"
	DeliveryDelivered  DeliveryStatus = "DELIVERED"
	DeliveryDeadLetter DeliveryStatus = "DEAD_LETTER"
)

// PayoutStatus represents the lifecycle state of an outbound payout (withdrawal).
type PayoutStatus string

const (
	PayoutPending    PayoutStatus = "PENDING"
	PayoutProcessing PayoutStatus = "PROCESSING"
	PayoutSucceeded  PayoutStatus = "SUCCEEDED"
	PayoutFailed     PayoutStatus = "FAILED"
)

// PayoutDestination describes the simulated receiving account for an outbound payout.
type PayoutDestination struct {
	Type  string `json:"type"`
	Label string `json:"label"`
}

// Money uses integer minor units paired with an ISO-4217 currency code.
type Money struct {
	AmountMinor int64  `json:"amountMinor"`
	Currency    string `json:"currency"`
}

// MerchantBranding customizes the rendered mock checkout UI per merchant.
type MerchantBranding struct {
	DisplayName string `json:"displayName,omitempty" yaml:"displayName"`
	AccentColor string `json:"accentColor,omitempty" yaml:"accentColor"`
	LogoURL     string `json:"logoUrl,omitempty" yaml:"logoUrl"`
	FooterNote  string `json:"footerNote,omitempty" yaml:"footerNote"`
}

// FaultConfig configures optional fault injection behaviors for testing resilience.
type FaultConfig struct {
	WebhookDelayMs         int    `json:"webhookDelayMs,omitempty" yaml:"webhookDelayMs"`
	CorruptSignature       bool   `json:"corruptSignature,omitempty" yaml:"corruptSignature"`
	DuplicateDeliveryCount int    `json:"duplicateDeliveryCount,omitempty" yaml:"duplicateDeliveryCount"`
	AutoOutcome            string `json:"autoOutcome,omitempty" yaml:"autoOutcome"`
	AutoOutcomeDelayMs     int    `json:"autoOutcomeDelayMs,omitempty" yaml:"autoOutcomeDelayMs"`
}

// Merchant represents an isolated demo tenant with its own credentials and defaults.
type Merchant struct {
	ID                string           `json:"id"`
	DisplayName       string           `json:"displayName"`
	APIKey            string           `json:"-"`
	WebhookSecret     string           `json:"-"`
	DefaultWebhookURL string           `json:"defaultWebhookUrl,omitempty"`
	DefaultReturnURL  string           `json:"defaultReturnUrl,omitempty"`
	DefaultCurrency   string           `json:"defaultCurrency"`
	ProviderProfile   string           `json:"providerProfile"`
	Branding          MerchantBranding `json:"branding"`
	DefaultFault      FaultConfig      `json:"faultConfig"`
	IsActive          bool             `json:"isActive"`
	CreatedAt         time.Time        `json:"createdAt"`
	UpdatedAt         time.Time        `json:"updatedAt"`
}

// CustomerInfo stores optional buyer details for display in checkout UI and console.
type CustomerInfo struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	Phone string `json:"phone,omitempty"`
}

// PaymentInstruction stores mock asynchronous payment instructions (ATM / CVS).
type PaymentInstruction struct {
	Type          string    `json:"type"`
	BankCode      string    `json:"bankCode,omitempty"`
	AccountNumber string    `json:"accountNumber,omitempty"`
	PaymentCode   string    `json:"paymentCode,omitempty"`
	ExpiresAt     time.Time `json:"expiresAt"`
}

// PaymentSession represents a mock checkout session persisted in the store.
type PaymentSession struct {
	SessionID             string              `json:"sessionId"`
	MerchantID            string              `json:"merchantId"`
	ProviderProfile       string              `json:"providerProfile"`
	IdempotencyKey        string              `json:"idempotencyKey,omitempty"`
	OrderID               string              `json:"orderId"`
	OrderNumber           string              `json:"orderNumber"`
	Status                SessionStatus       `json:"status"`
	AmountMinor           int64               `json:"amountMinor"`
	CapturedAmountMinor   int64               `json:"capturedAmountMinor"`
	RefundedAmountMinor   int64               `json:"refundedAmountMinor"`
	Currency              string              `json:"currency"`
	CaptureMethod         CaptureMethod       `json:"captureMethod"`
	PaymentMethod         PaymentMethod       `json:"paymentMethod,omitempty"`
	AllowedPaymentMethods []PaymentMethod     `json:"allowedPaymentMethods"`
	WebhookURL            string              `json:"webhookUrl"`
	ReturnURL             string              `json:"returnUrl"`
	Customer              CustomerInfo        `json:"customer"`
	Metadata              map[string]string   `json:"metadata"`
	PaymentInstruction    *PaymentInstruction `json:"paymentInstruction,omitempty"`
	FaultConfig           FaultConfig         `json:"faultConfig"`
	FailureCode           *string             `json:"failureCode,omitempty"`
	FailureReason         *string             `json:"failureReason,omitempty"`
	LastEventID           *string             `json:"lastEventId,omitempty"`
	LastEventType         *string             `json:"lastEventType,omitempty"`
	LastEventPayload      []byte              `json:"-"`
	LastEventContentType  string              `json:"-"`
	ExpiresAt             time.Time           `json:"expiresAt"`
	CreatedAt             time.Time           `json:"createdAt"`
	UpdatedAt             time.Time           `json:"updatedAt"`
}

// Payout represents an outbound payout (withdrawal) persisted in the store.
type Payout struct {
	PayoutID             string            `json:"payoutId"`
	MerchantID           string            `json:"merchantId"`
	ProviderProfile      string            `json:"providerProfile"`
	IdempotencyKey       string            `json:"idempotencyKey,omitempty"`
	ReferenceID          string            `json:"referenceId"`
	OrderNumber          string            `json:"orderNumber"`
	Status               PayoutStatus      `json:"status"`
	AmountMinor          int64             `json:"amountMinor"`
	Currency             string            `json:"currency"`
	Destination          PayoutDestination `json:"destination"`
	WebhookURL           string            `json:"webhookUrl"`
	Metadata             map[string]string `json:"metadata"`
	FaultConfig          FaultConfig       `json:"faultConfig"`
	FailureCode          *string           `json:"failureCode,omitempty"`
	FailureReason        *string           `json:"failureReason,omitempty"`
	LastEventID          *string           `json:"lastEventId,omitempty"`
	LastEventType        *string           `json:"lastEventType,omitempty"`
	LastEventPayload     []byte            `json:"-"`
	LastEventContentType string            `json:"-"`
	CreatedAt            time.Time         `json:"createdAt"`
	UpdatedAt            time.Time         `json:"updatedAt"`
}

// RefundRecord represents a full or partial refund attempt against a session.
type RefundRecord struct {
	RefundID    string       `json:"refundId"`
	SessionID   string       `json:"sessionId"`
	MerchantID  string       `json:"merchantId"`
	Status      RefundStatus `json:"status"`
	AmountMinor int64        `json:"amountMinor"`
	Currency    string       `json:"currency"`
	Reason      string       `json:"reason"`
	CreatedAt   time.Time    `json:"createdAt"`
}

// WebhookDelivery represents a durable outbox delivery item.
type WebhookDelivery struct {
	ID               string         `json:"id"`
	SessionID        string         `json:"sessionId,omitempty"`
	PayoutID         string         `json:"payoutId,omitempty"`
	MerchantID       string         `json:"merchantId"`
	ProviderProfile  string         `json:"providerProfile"`
	EventID          string         `json:"eventId"`
	EventType        string         `json:"eventType"`
	TargetURL        string         `json:"targetUrl"`
	ContentType      string         `json:"contentType"`
	Payload          []byte         `json:"payload"`
	CorruptSignature bool           `json:"corruptSignature"`
	Status           DeliveryStatus `json:"status"`
	Attempts         int32          `json:"attempts"`
	MaxAttempts      int32          `json:"maxAttempts"`
	NextAttemptAt    time.Time      `json:"nextAttemptAt"`
	LastHTTPStatus   *int32         `json:"lastHttpStatus,omitempty"`
	LastError        *string        `json:"lastError,omitempty"`
	CreatedAt        time.Time      `json:"createdAt"`
	UpdatedAt        time.Time      `json:"updatedAt"`
}

// WebhookAttempt records an individual HTTP POST attempt for a delivery.
type WebhookAttempt struct {
	ID                  string            `json:"id"`
	DeliveryID          string            `json:"deliveryId"`
	SessionID           string            `json:"sessionId,omitempty"`
	PayoutID            string            `json:"payoutId,omitempty"`
	EventID             string            `json:"eventId"`
	EventType           string            `json:"eventType"`
	AttemptNumber       int32             `json:"attemptNumber"`
	RequestHeaders      map[string]string `json:"requestHeaders"`
	HTTPStatus          *int32            `json:"httpStatus"`
	ResponseBodySnippet *string           `json:"responseBodySnippet,omitempty"`
	LatencyMs           int64             `json:"latencyMs"`
	ErrorMessage        *string           `json:"errorMessage,omitempty"`
	DeliveredAt         time.Time         `json:"deliveredAt"`
}

// CanonicalEvent is the provider-agnostic event passed to a ProviderProfile to serialize.
type CanonicalEvent struct {
	EventID            string              `json:"eventId"`
	EventType          string              `json:"eventType"`
	SessionID          string              `json:"sessionId,omitempty"`
	PayoutID           string              `json:"payoutId,omitempty"`
	ReferenceID        string              `json:"referenceId,omitempty"`
	OrderNumber        string              `json:"orderNumber,omitempty"`
	Destination        *PayoutDestination  `json:"destination,omitempty"`
	MerchantID         string              `json:"merchantId"`
	OrderID            string              `json:"orderId,omitempty"`
	Amount             Money               `json:"amount"`
	PaymentMethod      PaymentMethod       `json:"paymentMethod,omitempty"`
	FailureCode        *string             `json:"failureCode,omitempty"`
	FailureReason      *string             `json:"failureReason,omitempty"`
	RefundID           string              `json:"refundId,omitempty"`
	Metadata           map[string]string   `json:"metadata,omitempty"`
	PaymentInstruction *PaymentInstruction `json:"paymentInstruction,omitempty"`
	OccurredAt         time.Time           `json:"occurredAt"`
}

// NewUUIDv7 returns a time-ordered UUIDv7 or falls back to UUIDv4 if generation fails.
func NewUUIDv7() uuid.UUID {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.New()
	}
	return id
}

// NewPrefixedID creates a compact prefixed UUIDv7 identifier (e.g., "ps_019...").
func NewPrefixedID(prefix string) string {
	return prefix + strings.ReplaceAll(NewUUIDv7().String(), "-", "")
}

var hexColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// ValidateHTTPURL ensures a URL is absolute and uses only http or https schemes.
func ValidateHTTPURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("URL must not be empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("URL scheme %q is not allowed (only http/https)", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("URL host must not be empty")
	}
	return nil
}

// ValidateHexColor validates a 6-digit CSS hex color string (e.g., "#0e7490").
func ValidateHexColor(c string) error {
	trimmed := strings.TrimSpace(c)
	if trimmed == "" {
		return nil
	}
	if !hexColorRe.MatchString(trimmed) {
		return fmt.Errorf("color %q must match #RRGGBB", c)
	}
	return nil
}

// NormalizeAllowedPaymentMethods sanitizes payment method lists and provides all defaults when empty.
func NormalizeAllowedPaymentMethods(methods []PaymentMethod) ([]PaymentMethod, error) {
	if len(methods) == 0 {
		return []PaymentMethod{MethodCard, MethodATM, MethodCVS, MethodWallet}, nil
	}
	seen := make(map[PaymentMethod]bool, len(methods))
	out := make([]PaymentMethod, 0, len(methods))
	for _, m := range methods {
		norm := PaymentMethod(strings.ToLower(strings.TrimSpace(string(m))))
		switch norm {
		case MethodCard, MethodATM, MethodCVS, MethodWallet:
			if !seen[norm] {
				seen[norm] = true
				out = append(out, norm)
			}
		default:
			return nil, fmt.Errorf("unsupported payment method %q", m)
		}
	}
	return out, nil
}
