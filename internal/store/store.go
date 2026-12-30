package store

import (
	"context"
	"errors"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
)

var (
	// ErrNotFound indicates the requested record does not exist.
	ErrNotFound = errors.New("record not found")
	// ErrConflict indicates a uniqueness or state conflict in storage.
	ErrConflict = errors.New("record conflict")
)

// SessionFilter filters paginated session queries.
type SessionFilter struct {
	MerchantID  string
	Status      string
	OrderQuery  string
	Page        int
	PageSize    int
}

// SessionPage holds a page of payment sessions with total count.
type SessionPage struct {
	Items      []domain.PaymentSession
	Page       int
	PageSize   int
	TotalItems int
}

// DeliveryFilter filters paginated webhook outbox delivery queries.
type DeliveryFilter struct {
	MerchantID string
	SessionID  string
	Status     string
	EventType  string
	Page       int
	PageSize   int
}

// DeliveryPage holds a page of webhook deliveries with total count.
type DeliveryPage struct {
	Items      []domain.WebhookDelivery
	Page       int
	PageSize   int
	TotalItems int
}

// OverviewStats aggregates high-level console KPIs.
type OverviewStats struct {
	TotalMerchants      int            `json:"totalMerchants"`
	TotalSessions       int            `json:"totalSessions"`
	SessionsByStatus    map[string]int `json:"sessionsByStatus"`
	PendingDeliveries   int            `json:"pendingDeliveries"`
	DeliveredDeliveries int            `json:"deliveredDeliveries"`
	DeadLetterCount     int            `json:"deadLetterCount"`
}

// Store defines the pluggable persistence contract implemented by memory, sqlite, and postgres backends.
type Store interface {
	DriverName() string
	Ping(ctx context.Context) error
	Close() error
	WithTx(ctx context.Context, fn func(tx Tx) error) error

	UpsertMerchant(ctx context.Context, m domain.Merchant) error
	ListMerchants(ctx context.Context) ([]domain.Merchant, error)
	GetMerchantByID(ctx context.Context, id string) (domain.Merchant, error)
	GetMerchantByAPIKey(ctx context.Context, apiKey string) (domain.Merchant, error)

	GetSession(ctx context.Context, sessionID string) (domain.PaymentSession, error)
	ListSessions(ctx context.Context, filter SessionFilter) (SessionPage, error)
	ListRefundsBySession(ctx context.Context, sessionID string) ([]domain.RefundRecord, error)
	ListWebhookDeliveries(ctx context.Context, filter DeliveryFilter) (DeliveryPage, error)
	GetWebhookDelivery(ctx context.Context, deliveryID string) (domain.WebhookDelivery, error)
	ListWebhookAttemptsBySession(ctx context.Context, sessionID string) ([]domain.WebhookAttempt, error)
	ListWebhookAttemptsByDelivery(ctx context.Context, deliveryID string) ([]domain.WebhookAttempt, error)
	GetOverviewStats(ctx context.Context) (OverviewStats, error)
}

// Tx defines transactional operations executed atomically with row-level locking semantics.
type Tx interface {
	GetMerchantByID(ctx context.Context, id string) (domain.Merchant, error)
	GetSessionForUpdate(ctx context.Context, sessionID string) (domain.PaymentSession, error)
	GetSessionByIdempotencyKey(ctx context.Context, merchantID, key string) (domain.PaymentSession, error)
	CreateSession(ctx context.Context, s domain.PaymentSession) (domain.PaymentSession, error)
	UpdateSession(ctx context.Context, s domain.PaymentSession) (domain.PaymentSession, error)

	CreateRefund(ctx context.Context, r domain.RefundRecord) (domain.RefundRecord, error)

	EnqueueWebhookDelivery(ctx context.Context, d domain.WebhookDelivery) (domain.WebhookDelivery, error)
	ClaimDueDeliveries(ctx context.Context, now time.Time, limit int) ([]domain.WebhookDelivery, error)
	UpdateDeliveryResult(ctx context.Context, d domain.WebhookDelivery) error
	InsertWebhookAttempt(ctx context.Context, a domain.WebhookAttempt) error

	ListExpiredSessionsForUpdate(ctx context.Context, now time.Time, limit int) ([]domain.PaymentSession, error)
}

// NormalizePagination bounds page and pageSize consistently across all backends.
func NormalizePagination(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}
