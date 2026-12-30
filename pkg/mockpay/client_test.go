package mockpay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClientCreateSessionAndVerifyWebhook(t *testing.T) {
	const (
		apiKey = "mk_test"
		secret = "whsec_test"
	)
	fixedNow := time.Unix(1798500000, 0)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(HeaderAPIKey) != apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(ProblemDetail{Status: 401, Detail: "bad key"})
			return
		}
		switch r.URL.Path {
		case "/api/v1/sessions":
			if r.Header.Get(HeaderIdempotencyKey) != "idem-abc" {
				t.Errorf("missing idempotency key header")
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(Session{
				SessionID:   "ps_123",
				OrderID:     "ord_123",
				Status:      "PENDING",
				CheckoutURL: "http://internal:8081/checkout/ps_123",
			})
		case "/api/v1/refunds":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(RefundRecord{RefundID: "rf_1", SessionID: "ps_123", Status: "SUCCEEDED"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, apiKey, secret, WithClock(func() time.Time { return fixedNow }), WithPublicBaseURL("https://pay.demo.local"))
	sess, err := client.CreateSession(context.Background(), CreateSessionRequest{
		OrderID:     "ord_123",
		OrderNumber: "ORD-123",
		Amount:      Money{AmountMinor: 1200, Currency: "TWD"},
		WebhookURL:  "https://demo.local/webhook",
		ReturnURL:   "https://demo.local/return",
	}, WithIdempotencyKey("idem-abc"))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if sess.SessionID != "ps_123" {
		t.Fatalf("unexpected session: %+v", sess)
	}

	raw := []byte(`{"eventId":"evt_1","eventType":"payment.succeeded","sessionId":"ps_123","orderId":"ord_123","amount":{"amountMinor":1200,"currency":"TWD"},"occurredAt":"2026-12-29T00:00:00Z"}`)
	sig := SignPayload(secret, fixedNow, raw)
	evt, err := client.VerifyAndParseWebhook(raw, map[string]string{
		"x-payment-signature": sig,
		"x-payment-event-id":  "evt_1",
	})
	if err != nil || evt.EventType != "payment.succeeded" {
		t.Fatalf("VerifyAndParseWebhook failed: evt=%+v err=%v", evt, err)
	}
	if _, err := client.VerifyAndParseWebhook(raw, map[string]string{
		HeaderSignature: sig,
		HeaderEventID:   "evt_mismatch",
	}); err == nil {
		t.Fatal("expected event id mismatch error")
	}

	rec, err := client.CreateRefund(context.Background(), RefundRequest{
		SessionID: "ps_123",
		Amount:    Money{AmountMinor: 1200, Currency: "TWD"},
		Reason:    "return",
	})
	if err != nil || rec.RefundID != "rf_1" {
		t.Fatalf("CreateRefund failed: rec=%+v err=%v", rec, err)
	}
}
