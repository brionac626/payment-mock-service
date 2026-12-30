package provider_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/internal/provider/standard"
	"github.com/brionac626/payment-mock-service/internal/provider/stripecompat"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

func TestRegistryAndProfiles(t *testing.T) {
	reg := provider.NewRegistry()
	reg.Register(standard.New())
	reg.Register(stripecompat.New())

	names := reg.Names()
	if len(names) != 2 || names[0] != "standard" || names[1] != "stripe-compat" {
		t.Fatalf("unexpected registered profiles: %v", names)
	}

	merchant := domain.Merchant{ID: "demo", WebhookSecret: "whsec_demo"}
	now := time.Unix(1798500000, 0).UTC()
	evt := domain.CanonicalEvent{
		EventID:    "evt_1",
		EventType:  "payment.succeeded",
		SessionID:  "ps_1",
		MerchantID: "demo",
		OrderID:    "ord_1",
		Amount:     domain.Money{AmountMinor: 1500, Currency: "TWD"},
		OccurredAt: now,
	}

	// Standard profile
	std, _ := reg.Get(standard.ProfileName)
	body, ct, err := std.BuildWebhookBody(merchant, evt)
	if err != nil || ct != "application/json" {
		t.Fatalf("standard BuildWebhookBody failed: ct=%s err=%v", ct, err)
	}
	headers := std.SignDelivery(merchant, evt.EventID, body, now, false)
	if err := mockpay.VerifySignature(merchant.WebhookSecret, headers[mockpay.HeaderSignature], body, now, time.Minute); err != nil {
		t.Fatalf("standard signature failed verification: %v", err)
	}
	badHeaders := std.SignDelivery(merchant, evt.EventID, body, now, true)
	if err := mockpay.VerifySignature(merchant.WebhookSecret, badHeaders[mockpay.HeaderSignature], body, now, time.Minute); err == nil {
		t.Fatal("expected corrupted standard signature to fail verification")
	}

	// Stripe-compat profile
	sc, _ := reg.Get(stripecompat.ProfileName)
	sBody, _, err := sc.BuildWebhookBody(merchant, evt)
	if err != nil {
		t.Fatalf("stripecompat BuildWebhookBody failed: %v", err)
	}
	var env struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(sBody, &env); err != nil || env.Type != "checkout.session.completed" {
		t.Fatalf("unexpected stripe envelope: %s err=%v", string(sBody), err)
	}
	sHeaders := sc.SignDelivery(merchant, evt.EventID, sBody, now, false)
	if err := mockpay.VerifySignature(merchant.WebhookSecret, sHeaders[stripecompat.HeaderSignature], sBody, now, time.Minute); err != nil {
		t.Fatalf("stripecompat signature failed verification: %v", err)
	}
}
