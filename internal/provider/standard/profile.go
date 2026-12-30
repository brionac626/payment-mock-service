package standard

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

const ProfileName = "standard"

// Profile implements the 100% v1-compatible payment-mock webhook and header format.
type Profile struct{}

// New returns the standard v1 provider profile.
func New() *Profile {
	return &Profile{}
}

func (p *Profile) Name() string { return ProfileName }

type wirePayload struct {
	EventID            string                     `json:"eventId"`
	EventType          string                     `json:"eventType"`
	SessionID          string                     `json:"sessionId,omitempty"`
	PayoutID           string                     `json:"payoutId,omitempty"`
	ReferenceID        string                     `json:"referenceId,omitempty"`
	OrderNumber        string                     `json:"orderNumber,omitempty"`
	Destination        *domain.PayoutDestination  `json:"destination,omitempty"`
	MerchantID         string                     `json:"merchantId,omitempty"`
	OrderID            string                     `json:"orderId,omitempty"`
	Amount             domain.Money               `json:"amount"`
	PaymentMethod      domain.PaymentMethod       `json:"paymentMethod,omitempty"`
	FailureCode        *string                    `json:"failureCode,omitempty"`
	FailureReason      *string                    `json:"failureReason"`
	RefundID           string                     `json:"refundId,omitempty"`
	Metadata           map[string]string          `json:"metadata,omitempty"`
	PaymentInstruction *domain.PaymentInstruction `json:"paymentInstruction,omitempty"`
	OccurredAt         time.Time                  `json:"occurredAt"`
}

func (p *Profile) BuildWebhookBody(_ domain.Merchant, event domain.CanonicalEvent) ([]byte, string, error) {
	var meta map[string]string
	if len(event.Metadata) > 0 {
		meta = event.Metadata
	}
	payload := wirePayload{
		EventID:            event.EventID,
		EventType:          event.EventType,
		SessionID:          event.SessionID,
		PayoutID:           event.PayoutID,
		ReferenceID:        event.ReferenceID,
		OrderNumber:        event.OrderNumber,
		Destination:        event.Destination,
		MerchantID:         event.MerchantID,
		OrderID:            event.OrderID,
		Amount:             event.Amount,
		PaymentMethod:      event.PaymentMethod,
		FailureCode:        event.FailureCode,
		FailureReason:      event.FailureReason,
		RefundID:           event.RefundID,
		Metadata:           meta,
		PaymentInstruction: event.PaymentInstruction,
		OccurredAt:         event.OccurredAt,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	return raw, "application/json", nil
}

func (p *Profile) SignDelivery(merchant domain.Merchant, eventID string, rawBody []byte, now time.Time, corruptSig bool) map[string]string {
	sig := mockpay.SignPayload(merchant.WebhookSecret, now, rawBody)
	if corruptSig {
		// Flip the trailing hex nibble while keeping valid t=...,v1=... syntax so verifiers fail signature comparison.
		if strings.HasSuffix(sig, "0") {
			sig = sig[:len(sig)-1] + "1"
		} else if len(sig) > 0 {
			sig = sig[:len(sig)-1] + "0"
		}
	}
	return map[string]string{
		mockpay.HeaderEventID:   eventID,
		mockpay.HeaderSignature: sig,
	}
}

// RegisterRoutes is a no-op because standard v1 routes live at /api/v1/*.
func (p *Profile) RegisterRoutes(_ *echo.Group, _ provider.ServiceFacade) {}
