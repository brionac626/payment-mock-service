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

func TestClientPayoutMethodsAndVerifyWebhook(t *testing.T) {
	const (
		apiKey = "mk_po_test"
		secret = "whsec_po_test"
	)
	fixedNow := time.Unix(1798500000, 0)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/payouts":
			if r.Header.Get(HeaderAPIKey) != apiKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get(HeaderIdempotencyKey) != "po-idem-1" {
				t.Errorf("missing payout idempotency key header")
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(Payout{
				PayoutID:    "po_123",
				ReferenceID: "wd_123",
				OrderNumber: "WD-123",
				Status:      "PENDING",
				Amount:      Money{AmountMinor: 5000, Currency: "USD"},
				Destination: PayoutDestination{Type: "bank_account", Label: "Demo Bank ****1234"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/payouts/po_123":
			if r.Header.Get(HeaderAPIKey) != apiKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(Payout{PayoutID: "po_123", ReferenceID: "wd_123", Status: "PENDING"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/payouts":
			if r.Header.Get(HeaderAPIKey) != apiKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("status") != "PENDING" || r.URL.Query().Get("referenceQuery") != "wd_" {
				t.Errorf("unexpected list query: %s", r.URL.RawQuery)
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(ListPayoutsResponse{
				Items:      []Payout{{PayoutID: "po_123", ReferenceID: "wd_123", Status: "PENDING"}},
				Page:       1,
				PageSize:   10,
				TotalItems: 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/payouts/po_123/simulate":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(SimulatePayoutResponse{
				Payout:             Payout{PayoutID: "po_123", ReferenceID: "wd_123", Status: "SUCCEEDED"},
				TriggeredEventType: "payout.succeeded",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, apiKey, secret, WithClock(func() time.Time { return fixedNow }))
	po, err := client.CreatePayout(context.Background(), CreatePayoutRequest{
		ReferenceID: "wd_123",
		OrderNumber: "WD-123",
		Amount:      Money{AmountMinor: 5000, Currency: "USD"},
		Destination: PayoutDestination{Type: "bank_account", Label: "Demo Bank ****1234"},
	}, WithIdempotencyKey("po-idem-1"))
	if err != nil || po.PayoutID != "po_123" {
		t.Fatalf("CreatePayout failed: po=%+v err=%v", po, err)
	}

	got, err := client.GetPayout(context.Background(), "po_123")
	if err != nil || got.PayoutID != "po_123" {
		t.Fatalf("GetPayout failed: got=%+v err=%v", got, err)
	}

	list, err := client.ListPayouts(context.Background(), "PENDING", "wd_", 1, 10)
	if err != nil || list.TotalItems != 1 || len(list.Items) != 1 {
		t.Fatalf("ListPayouts failed: list=%+v err=%v", list, err)
	}

	sim, err := client.SimulatePayout(context.Background(), "po_123", SimulatePayoutRequest{Action: "succeed"})
	if err != nil || sim.Payout.Status != "SUCCEEDED" || sim.TriggeredEventType != "payout.succeeded" {
		t.Fatalf("SimulatePayout failed: sim=%+v err=%v", sim, err)
	}

	raw := []byte(`{"eventId":"evt_po_1","eventType":"payout.succeeded","payoutId":"po_123","referenceId":"wd_123","orderNumber":"WD-123","amount":{"amountMinor":5000,"currency":"USD"},"destination":{"type":"bank_account","label":"Demo Bank ****1234"},"occurredAt":"2026-12-30T00:00:00Z"}`)
	sig := SignPayload(secret, fixedNow, raw)
	evt, err := client.VerifyAndParsePayoutWebhook(raw, map[string]string{
		HeaderSignature: sig,
		HeaderEventID:   "evt_po_1",
	})
	if err != nil || evt.PayoutID != "po_123" || evt.EventType != "payout.succeeded" {
		t.Fatalf("VerifyAndParsePayoutWebhook failed: evt=%+v err=%v", evt, err)
	}

	// Corrupted signature must fail
	if _, err := client.VerifyAndParsePayoutWebhook(raw, map[string]string{
		HeaderSignature: sig[:len(sig)-1] + "z",
		HeaderEventID:   "evt_po_1",
	}); err == nil {
		t.Fatal("expected corrupted signature error")
	}

	// Mismatched event ID must fail
	if _, err := client.VerifyAndParsePayoutWebhook(raw, map[string]string{
		HeaderSignature: sig,
		HeaderEventID:   "evt_wrong",
	}); err == nil {
		t.Fatal("expected mismatched event id error")
	}
}
