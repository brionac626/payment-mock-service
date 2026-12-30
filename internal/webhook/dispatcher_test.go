package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/internal/provider/standard"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/store/memory"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

func TestDispatcherRetryDeadLetterAndFreshSigning(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	reg := provider.NewRegistry()
	reg.Register(standard.New())

	secret := "whsec_dispatcher_test"
	if err := st.UpsertMerchant(ctx, domain.Merchant{
		ID:              "m1",
		DisplayName:     "M1",
		APIKey:          "k1",
		WebhookSecret:   secret,
		ProviderProfile: "standard",
		DefaultCurrency: "TWD",
		IsActive:        true,
	}); err != nil {
		t.Fatalf("upsert merchant: %v", err)
	}

	var hits atomic.Int32
	var lastSig atomic.Value
	var lastBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		lastSig.Store(r.Header.Get(mockpay.HeaderSignature))
		buf := make([]byte, 1024)
		sz, _ := r.Body.Read(buf)
		lastBody.Store(string(buf[:sz]))
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("temporary outage"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	clock := time.Unix(1798500000, 0).UTC()
	disp := NewDispatcher(st, reg, Config{
		RetryDelays: []time.Duration{10 * time.Minute},
		Now:         func() time.Time { return clock },
	})

	sess := domain.PaymentSession{
		SessionID:       "ps_1",
		MerchantID:      "m1",
		ProviderProfile: "standard",
		OrderID:         "ord_1",
		OrderNumber:     "ORD-1",
		Status:          domain.StatusSucceeded,
		AmountMinor:     1000,
		Currency:        "TWD",
		CaptureMethod:   domain.CaptureAutomatic,
		WebhookURL:      srv.URL,
		ReturnURL:       "http://localhost:3000/return",
		ExpiresAt:       clock.Add(time.Hour),
	}
	raw := []byte(`{"eventId":"evt_retry","eventType":"payment.succeeded"}`)
	if err := st.WithTx(ctx, func(tx store.Tx) error {
		if _, err := tx.CreateSession(ctx, sess); err != nil {
			return err
		}
		_, err := tx.EnqueueWebhookDelivery(ctx, domain.WebhookDelivery{
			ID:              "dlv_1",
			SessionID:       "ps_1",
			MerchantID:      "m1",
			ProviderProfile: "standard",
			EventID:         "evt_retry",
			EventType:       "payment.succeeded",
			TargetURL:       srv.URL,
			ContentType:     "application/json",
			Payload:         raw,
			Status:          domain.DeliveryPending,
			MaxAttempts:     2,
			NextAttemptAt:   clock,
		})
		return err
	}); err != nil {
		t.Fatalf("seed delivery: %v", err)
	}

	// Attempt 1 -> 500, scheduled 10m later
	if n, err := disp.ProcessDueOnce(ctx); err != nil || n != 1 {
		t.Fatalf("attempt 1 failed: n=%d err=%v", n, err)
	}
	dlv, _ := st.GetWebhookDelivery(ctx, "dlv_1")
	if dlv.Status != domain.DeliveryPending || dlv.Attempts != 1 {
		t.Fatalf("expected PENDING with 1 attempt, got %+v", dlv)
	}

	// Advance clock by 10m -> Attempt 2 should re-sign with fresh clock timestamp (passes 5m skew!)
	clock = clock.Add(10 * time.Minute)
	if n, err := disp.ProcessDueOnce(ctx); err != nil || n != 1 {
		t.Fatalf("attempt 2 failed: n=%d err=%v", n, err)
	}
	dlv, _ = st.GetWebhookDelivery(ctx, "dlv_1")
	if dlv.Status != domain.DeliveryDelivered || dlv.Attempts != 2 {
		t.Fatalf("expected DELIVERED with 2 attempts, got %+v", dlv)
	}
	if err := mockpay.VerifySignature(secret, lastSig.Load().(string), []byte(lastBody.Load().(string)), clock, 5*time.Minute); err != nil {
		t.Fatalf("expected retry signature signed with fresh timestamp, got %v", err)
	}

	// Test dead-letter exhaustion on corrupt endpoint
	if err := st.WithTx(ctx, func(tx store.Tx) error {
		_, err := tx.EnqueueWebhookDelivery(ctx, domain.WebhookDelivery{
			ID:              "dlv_dl",
			SessionID:       "ps_1",
			MerchantID:      "m1",
			ProviderProfile: "standard",
			EventID:         "evt_dl",
			EventType:       "payment.failed",
			TargetURL:       "http://127.0.0.1:1/unreachable",
			ContentType:     "application/json",
			Payload:         raw,
			Status:          domain.DeliveryPending,
			MaxAttempts:     1,
			NextAttemptAt:   clock,
		})
		return err
	}); err != nil {
		t.Fatalf("seed dl delivery: %v", err)
	}
	if _, err := disp.ProcessDueOnce(ctx); err != nil {
		t.Fatalf("process dl delivery: %v", err)
	}
	dl, _ := st.GetWebhookDelivery(ctx, "dlv_dl")
	if dl.Status != domain.DeliveryDeadLetter {
		t.Fatalf("expected DEAD_LETTER, got %s", dl.Status)
	}
}
