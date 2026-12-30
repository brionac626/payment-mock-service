package mockpay

import "time"

// Money represents an integer minor-unit amount paired with an ISO-4217 currency code.
type Money struct {
	AmountMinor int64  `json:"amountMinor"`
	Currency    string `json:"currency"`
}

// CustomerInfo describes optional buyer metadata shown on the mock checkout UI.
type CustomerInfo struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	Phone string `json:"phone,omitempty"`
}

// PaymentInstruction represents simulated ATM virtual account or CVS barcode instructions.
type PaymentInstruction struct {
	Type          string    `json:"type"`
	BankCode      string    `json:"bankCode,omitempty"`
	AccountNumber string    `json:"accountNumber,omitempty"`
	PaymentCode   string    `json:"paymentCode,omitempty"`
	ExpiresAt     time.Time `json:"expiresAt"`
}

// FaultConfig configures optional fault injection behaviors per session or simulation call.
type FaultConfig struct {
	WebhookDelayMs         int    `json:"webhookDelayMs,omitempty"`
	CorruptSignature       bool   `json:"corruptSignature,omitempty"`
	DuplicateDeliveryCount int    `json:"duplicateDeliveryCount,omitempty"`
	AutoOutcome            string `json:"autoOutcome,omitempty"`
	AutoOutcomeDelayMs     int    `json:"autoOutcomeDelayMs,omitempty"`
}

// CreateSessionRequest matches POST /api/v1/sessions (v1 compatible + optional extensions).
type CreateSessionRequest struct {
	OrderID               string            `json:"orderId"`
	OrderNumber           string            `json:"orderNumber"`
	Amount                Money             `json:"amount"`
	WebhookURL            string            `json:"webhookUrl,omitempty"`
	ReturnURL             string            `json:"returnUrl,omitempty"`
	ExpiresInSeconds      int               `json:"expiresInSeconds,omitempty"`
	CaptureMethod         string            `json:"captureMethod,omitempty"`
	AllowedPaymentMethods []string          `json:"allowedPaymentMethods,omitempty"`
	ProviderProfile       string            `json:"providerProfile,omitempty"`
	Customer              *CustomerInfo     `json:"customer,omitempty"`
	Metadata              map[string]string `json:"metadata,omitempty"`
	FaultConfig           *FaultConfig      `json:"faultConfig,omitempty"`
}

// WebhookAttempt represents a logged webhook delivery attempt.
type WebhookAttempt struct {
	EventID       string    `json:"eventId"`
	EventType     string    `json:"eventType"`
	AttemptNumber int32     `json:"attemptNumber"`
	HTTPStatus    *int32    `json:"httpStatus"`
	DeliveredAt   time.Time `json:"deliveredAt"`
}

// RefundRecord matches RefundRecord schema in OpenAPI.
type RefundRecord struct {
	RefundID  string    `json:"refundId"`
	SessionID string    `json:"sessionId"`
	Status    string    `json:"status"`
	Amount    Money     `json:"amount"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Session matches PaymentSession schema in OpenAPI (v1 compatible + optional extensions).
type Session struct {
	SessionID             string              `json:"sessionId"`
	MerchantID            string              `json:"merchantId,omitempty"`
	ProviderProfile       string              `json:"providerProfile,omitempty"`
	OrderID               string              `json:"orderId"`
	OrderNumber           string              `json:"orderNumber"`
	Status                string              `json:"status"`
	Amount                Money               `json:"amount"`
	CapturedAmount        *Money              `json:"capturedAmount,omitempty"`
	RefundedAmount        *Money              `json:"refundedAmount,omitempty"`
	CaptureMethod         string              `json:"captureMethod,omitempty"`
	PaymentMethod         string              `json:"paymentMethod,omitempty"`
	AllowedPaymentMethods []string            `json:"allowedPaymentMethods,omitempty"`
	CheckoutURL           string              `json:"checkoutUrl"`
	ReturnURL             string              `json:"returnUrl"`
	Customer              *CustomerInfo       `json:"customer,omitempty"`
	Metadata              map[string]string   `json:"metadata,omitempty"`
	PaymentInstruction    *PaymentInstruction `json:"paymentInstruction,omitempty"`
	FailureCode           *string             `json:"failureCode,omitempty"`
	FailureReason         *string             `json:"failureReason"`
	Refunds               []RefundRecord      `json:"refunds,omitempty"`
	WebhookAttempts       []WebhookAttempt    `json:"webhookAttempts"`
	ExpiresAt             time.Time           `json:"expiresAt"`
	CreatedAt             time.Time           `json:"createdAt"`
}

// ListSessionsResponse matches GET /api/v1/sessions.
type ListSessionsResponse struct {
	Items      []Session `json:"items"`
	Page       int       `json:"page"`
	PageSize   int       `json:"pageSize"`
	TotalItems int       `json:"totalItems"`
}

// RefundRequest matches POST /api/v1/refunds.
type RefundRequest struct {
	SessionID       string `json:"sessionId"`
	Amount          Money  `json:"amount"`
	Reason          string `json:"reason"`
	SimulateFailure bool   `json:"simulateFailure,omitempty"`
}

// CaptureRequest matches POST /api/v1/sessions/:sessionId/capture.
type CaptureRequest struct {
	Amount *Money `json:"amount,omitempty"`
}

// SimulateRequest matches POST /api/v1/sessions/:sessionId/simulate.
type SimulateRequest struct {
	Action                 string `json:"action"`
	PaymentMethod          string `json:"paymentMethod,omitempty"`
	FailureCode            string `json:"failureCode,omitempty"`
	FailureReason          string `json:"failureReason,omitempty"`
	DelayMs                int    `json:"delayMs,omitempty"`
	CorruptSignature       bool   `json:"corruptSignature,omitempty"`
	DuplicateDeliveryCount int    `json:"duplicateDeliveryCount,omitempty"`
}

// SimulateResponse matches SimulatePaymentResponse in OpenAPI.
type SimulateResponse struct {
	Session            Session `json:"session"`
	TriggeredEventType string  `json:"triggeredEventType"`
	RedirectURL        string  `json:"redirectUrl"`
}

// WebhookEvent represents a verified webhook event from the standard provider profile.
type WebhookEvent struct {
	EventID            string              `json:"eventId"`
	EventType          string              `json:"eventType"`
	SessionID          string              `json:"sessionId"`
	MerchantID         string              `json:"merchantId,omitempty"`
	OrderID            string              `json:"orderId"`
	Amount             Money               `json:"amount"`
	PaymentMethod      string              `json:"paymentMethod,omitempty"`
	FailureCode        *string             `json:"failureCode,omitempty"`
	FailureReason      *string             `json:"failureReason"`
	RefundID           string              `json:"refundId,omitempty"`
	Metadata           map[string]string   `json:"metadata,omitempty"`
	PaymentInstruction *PaymentInstruction `json:"paymentInstruction,omitempty"`
	OccurredAt         time.Time           `json:"occurredAt"`
}

// ProblemDetail mirrors RFC 7807 error responses returned by payment-mock-service.
type ProblemDetail struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance,omitempty"`
	TraceID  string `json:"traceId,omitempty"`
}

// PayoutDestination describes the receiving account for an outbound payout.
type PayoutDestination struct {
	Type  string `json:"type"`
	Label string `json:"label"`
}

// CreatePayoutRequest matches POST /api/v1/payouts.
type CreatePayoutRequest struct {
	ReferenceID     string            `json:"referenceId"`
	OrderNumber     string            `json:"orderNumber"`
	Amount          Money             `json:"amount"`
	Destination     PayoutDestination `json:"destination"`
	WebhookURL      string            `json:"webhookUrl,omitempty"`
	ProviderProfile string            `json:"providerProfile,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	FaultConfig     *FaultConfig      `json:"faultConfig,omitempty"`
}

// Payout matches Payout schema in OpenAPI.
type Payout struct {
	PayoutID        string            `json:"payoutId"`
	MerchantID      string            `json:"merchantId,omitempty"`
	ProviderProfile string            `json:"providerProfile,omitempty"`
	ReferenceID     string            `json:"referenceId"`
	OrderNumber     string            `json:"orderNumber"`
	Status          string            `json:"status"`
	Amount          Money             `json:"amount"`
	Destination     PayoutDestination `json:"destination"`
	FailureCode     *string           `json:"failureCode,omitempty"`
	FailureReason   *string           `json:"failureReason"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	WebhookAttempts []WebhookAttempt  `json:"webhookAttempts"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// ListPayoutsResponse matches GET /api/v1/payouts.
type ListPayoutsResponse struct {
	Items      []Payout `json:"items"`
	Page       int      `json:"page"`
	PageSize   int      `json:"pageSize"`
	TotalItems int      `json:"totalItems"`
}

// SimulatePayoutRequest matches POST /api/v1/payouts/:payoutId/simulate.
type SimulatePayoutRequest struct {
	Action                 string `json:"action"`
	FailureCode            string `json:"failureCode,omitempty"`
	FailureReason          string `json:"failureReason,omitempty"`
	DelayMs                int    `json:"delayMs,omitempty"`
	CorruptSignature       bool   `json:"corruptSignature,omitempty"`
	DuplicateDeliveryCount int    `json:"duplicateDeliveryCount,omitempty"`
}

// SimulatePayoutResponse matches SimulatePayoutResponse in OpenAPI.
type SimulatePayoutResponse struct {
	Payout             Payout `json:"payout"`
	TriggeredEventType string `json:"triggeredEventType"`
}

// PayoutWebhookEvent represents a verified webhook event for payout lifecycle transitions.
type PayoutWebhookEvent struct {
	EventID       string            `json:"eventId"`
	EventType     string            `json:"eventType"`
	PayoutID      string            `json:"payoutId"`
	MerchantID    string            `json:"merchantId,omitempty"`
	ReferenceID   string            `json:"referenceId"`
	OrderNumber   string            `json:"orderNumber,omitempty"`
	Amount        Money             `json:"amount"`
	Destination   PayoutDestination `json:"destination"`
	FailureCode   *string           `json:"failureCode,omitempty"`
	FailureReason *string           `json:"failureReason"`
	Metadata      map[string]string `json:"metadata,omitempty"`
	OccurredAt    time.Time         `json:"occurredAt"`
}
