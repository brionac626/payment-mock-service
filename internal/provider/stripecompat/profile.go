package stripecompat

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

const (
	ProfileName     = "stripe-compat"
	HeaderSignature = "Stripe-Signature"
)

// Profile demonstrates an extensible gateway adapter using Stripe-style checkout & webhook envelopes.
type Profile struct{}

// New returns the stripe-compat demonstration provider profile.
func New() *Profile {
	return &Profile{}
}

func (p *Profile) Name() string { return ProfileName }

type stripeEventEnvelope struct {
	ID      string           `json:"id"`
	Object  string           `json:"object"`
	Type    string           `json:"type"`
	Created int64            `json:"created"`
	Data    stripeEventData  `json:"data"`
}

type stripeEventData struct {
	Object map[string]any `json:"object"`
}

func mapEventType(canonical string) string {
	switch canonical {
	case "payment.succeeded", "payment.captured":
		return "checkout.session.completed"
	case "payment.expired":
		return "checkout.session.expired"
	case "payment.failed":
		return "payment_intent.payment_failed"
	case "payment.authorized":
		return "payment_intent.amount_capturable_updated"
	case "payment.voided":
		return "payment_intent.canceled"
	case "refund.succeeded":
		return "charge.refunded"
	case "refund.failed":
		return "charge.refund.failed"
	case "payout.processing":
		return "payout.created"
	case "payout.succeeded":
		return "payout.paid"
	case "payout.failed":
		return "payout.failed"
	default:
		return canonical
	}
}

func (p *Profile) BuildWebhookBody(merchant domain.Merchant, event domain.CanonicalEvent) ([]byte, string, error) {
	var obj map[string]any
	if event.PayoutID != "" {
		obj = map[string]any{
			"id":           event.PayoutID,
			"object":       "payout",
			"reference_id": event.ReferenceID,
			"amount":       event.Amount.AmountMinor,
			"currency":     strings.ToLower(event.Amount.Currency),
			"merchant_id":  merchant.ID,
			"destination":  event.Destination,
			"metadata":     event.Metadata,
		}
		if event.FailureReason != nil {
			obj["failure_code"] = event.FailureCode
			obj["failure_message"] = *event.FailureReason
		}
	} else {
		obj = map[string]any{
			"id":                  event.SessionID,
			"object":              "checkout.session",
			"client_reference_id": event.OrderID,
			"amount_total":        event.Amount.AmountMinor,
			"currency":            strings.ToLower(event.Amount.Currency),
			"merchant_id":         merchant.ID,
			"metadata":            event.Metadata,
		}
		if event.FailureReason != nil {
			obj["last_payment_error"] = map[string]any{
				"code":    event.FailureCode,
				"message": *event.FailureReason,
			}
		}
		if event.RefundID != "" {
			obj["refund_id"] = event.RefundID
		}
	}
	env := stripeEventEnvelope{
		ID:      event.EventID,
		Object:  "event",
		Type:    mapEventType(event.EventType),
		Created: event.OccurredAt.Unix(),
		Data:    stripeEventData{Object: obj},
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, "", err
	}
	return raw, "application/json", nil
}

func (p *Profile) SignDelivery(merchant domain.Merchant, eventID string, rawBody []byte, now time.Time, corruptSig bool) map[string]string {
	sig := mockpay.SignPayload(merchant.WebhookSecret, now, rawBody)
	if corruptSig {
		if strings.HasSuffix(sig, "0") {
			sig = sig[:len(sig)-1] + "1"
		} else if len(sig) > 0 {
			sig = sig[:len(sig)-1] + "0"
		}
	}
	return map[string]string{
		HeaderSignature:       sig,
		mockpay.HeaderEventID: eventID,
	}
}

type createCheckoutReq struct {
	ClientReferenceID string            `json:"client_reference_id"`
	OrderNumber       string            `json:"order_number"`
	AmountTotal       int64             `json:"amount_total"`
	Currency          string            `json:"currency"`
	SuccessURL        string            `json:"success_url"`
	WebhookURL        string            `json:"webhook_url"`
	ExpiresInSeconds  int               `json:"expires_in_seconds"`
	CustomerEmail     string            `json:"customer_email"`
	Metadata          map[string]string `json:"metadata"`
}

func (p *Profile) RegisterRoutes(group *echo.Group, facade provider.ServiceFacade) {
	group.POST("/v1/checkout/sessions", func(c echo.Context) error {
		apiKey := extractAPIKey(c.Request())
		merchant, err := facade.AuthenticateMerchant(c.Request().Context(), apiKey)
		if err != nil {
			return err
		}

		var req createCheckoutReq
		if err := c.Bind(&req); err != nil {
			return echo.NewHTTPError(http.StatusUnprocessableEntity, "invalid stripe-compat JSON payload")
		}
		orderNum := req.OrderNumber
		if orderNum == "" {
			orderNum = req.ClientReferenceID
		}
		sess, checkoutURL, err := facade.CreateSessionFromProvider(c.Request().Context(), merchant, provider.CreateSessionCommand{
			IdempotencyKey:   c.Request().Header.Get(mockpay.HeaderIdempotencyKey),
			OrderID:          req.ClientReferenceID,
			OrderNumber:      orderNum,
			Amount:           domain.Money{AmountMinor: req.AmountTotal, Currency: strings.ToUpper(req.Currency)},
			WebhookURL:       req.WebhookURL,
			ReturnURL:        req.SuccessURL,
			ExpiresInSeconds: req.ExpiresInSeconds,
			ProviderProfile:  ProfileName,
			Customer:         domain.CustomerInfo{Email: req.CustomerEmail},
			Metadata:         req.Metadata,
		})
		if err != nil {
			return err
		}
		return c.JSON(http.StatusCreated, map[string]any{
			"id":                  sess.SessionID,
			"object":              "checkout.session",
			"client_reference_id": sess.OrderID,
			"amount_total":        sess.AmountMinor,
			"currency":            strings.ToLower(sess.Currency),
			"status":              strings.ToLower(string(sess.Status)),
			"url":                 checkoutURL,
			"expires_at":          sess.ExpiresAt.Unix(),
		})
	})
}

func extractAPIKey(r *http.Request) string {
	if key := strings.TrimSpace(r.Header.Get(mockpay.HeaderAPIKey)); key != "" {
		return key
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}
