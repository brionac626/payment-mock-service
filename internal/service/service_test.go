package service

import (
	"context"
	"testing"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/internal/provider/standard"
	"github.com/brionac626/payment-mock-service/internal/store/memory"
	"github.com/brionac626/payment-mock-service/internal/webhook"
)

func newTestService(t *testing.T, clock func() time.Time) (*Service, domain.Merchant, domain.Merchant) {
	t.Helper()
	st := memory.New()
	reg := provider.NewRegistry()
	reg.Register(standard.New())
	disp := webhook.NewDispatcher(st, reg, webhook.Config{Now: clock})
	svc := NewService(st, reg, disp, Config{
		PublicBaseURL: "http://localhost:8081",
		Logger:        nil,
		Now:           clock,
	})
	t.Cleanup(svc.Close)

	m1 := domain.Merchant{
		ID:                "m1",
		DisplayName:       "M1",
		APIKey:            "k1",
		WebhookSecret:     "s1",
		DefaultWebhookURL: "http://127.0.0.1:1/m1",
		DefaultReturnURL:  "http://127.0.0.1:1/ret",
		DefaultCurrency:   "TWD",
		ProviderProfile:   "standard",
		IsActive:          true,
	}
	m2 := domain.Merchant{
		ID:                "m2",
		DisplayName:       "M2",
		APIKey:            "k2",
		WebhookSecret:     "s2",
		DefaultWebhookURL: "http://127.0.0.1:1/m2",
		DefaultReturnURL:  "http://127.0.0.1:1/ret",
		DefaultCurrency:   "TWD",
		ProviderProfile:   "standard",
		IsActive:          true,
	}
	if err := st.UpsertMerchant(context.Background(), m1); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertMerchant(context.Background(), m2); err != nil {
		t.Fatal(err)
	}
	return svc, m1, m2
}

func TestServiceCapturePartialRefundAndExpiryGuard(t *testing.T) {
	now := time.Unix(1798500000, 0).UTC()
	svc, m1, m2 := newTestService(t, func() time.Time { return now })
	ctx := context.Background()

	// Create manual-capture session with idempotency key
	s1, err := svc.CreateSession(ctx, m1, CreateSessionInput{
		IdempotencyKey: "idem-key-1",
		OrderID:        "ord_custom_1001",
		OrderNumber:    "ORD-1001",
		Amount:         domain.Money{AmountMinor: 1000, Currency: "TWD"},
		CaptureMethod:  domain.CaptureManual,
	})
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	// Repeating idempotency key returns same session
	s1Dup, err := svc.CreateSession(ctx, m1, CreateSessionInput{
		IdempotencyKey: "idem-key-1",
		OrderID:        "ord_custom_1001",
		OrderNumber:    "ORD-1001",
		Amount:         domain.Money{AmountMinor: 1000, Currency: "TWD"},
	})
	if err != nil || s1Dup.SessionID != s1.SessionID {
		t.Fatalf("expected idempotent session reuse, got %s vs %s err=%v", s1Dup.SessionID, s1.SessionID, err)
	}
	// Cross-merchant read blocked with 404
	if _, err := svc.GetSessionForMerchant(ctx, m2.ID, s1.SessionID); HTTPStatus(err) != 404 {
		t.Fatalf("expected 404 on cross-merchant read, got %v", err)
	}

	// Authorize -> partial capture (800)
	if _, err := svc.Simulate(ctx, s1.SessionID, SimulateInput{Action: ActionAuthorize}); err != nil {
		t.Fatalf("authorize failed: %v", err)
	}
	capAmt := domain.Money{AmountMinor: 800, Currency: "TWD"}
	captured, err := svc.CaptureSession(ctx, m1.ID, s1.SessionID, &capAmt)
	if err != nil || captured.Status != string(domain.StatusSucceeded) || captured.CapturedAmount.AmountMinor != 800 {
		t.Fatalf("capture failed: %+v err=%v", captured, err)
	}

	// Partial refund 300 -> PARTIALLY_REFUNDED
	rf1, err := svc.CreateRefund(ctx, m1.ID, RefundInput{
		SessionID: s1.SessionID,
		Amount:    domain.Money{AmountMinor: 300, Currency: "TWD"},
		Reason:    "partial 1",
	})
	if err != nil || rf1.Status != string(domain.RefundSucceeded) {
		t.Fatalf("refund 1 failed: %+v err=%v", rf1, err)
	}
	after1, _ := svc.GetSession(ctx, s1.SessionID)
	if after1.Status != string(domain.StatusPartiallyRefunded) || after1.RefundedAmount.AmountMinor != 300 {
		t.Fatalf("expected PARTIALLY_REFUNDED 300, got %+v", after1)
	}

	// Over-refund 600 (> remaining 500) -> 409
	if _, err := svc.CreateRefund(ctx, m1.ID, RefundInput{
		SessionID: s1.SessionID,
		Amount:    domain.Money{AmountMinor: 600, Currency: "TWD"},
		Reason:    "too much",
	}); HTTPStatus(err) != 409 {
		t.Fatalf("expected 409 on over-refund, got %v", err)
	}

	// Remaining refund 500 -> REFUNDED
	if _, err := svc.CreateRefund(ctx, m1.ID, RefundInput{
		SessionID: s1.SessionID,
		Amount:    domain.Money{AmountMinor: 500, Currency: "TWD"},
		Reason:    "final",
	}); err != nil {
		t.Fatalf("final refund failed: %v", err)
	}
	after2, _ := svc.GetSession(ctx, s1.SessionID)
	if after2.Status != string(domain.StatusRefunded) || after2.RefundedAmount.AmountMinor != 800 {
		t.Fatalf("expected REFUNDED 800, got %+v", after2)
	}

	// Expiry guard: simulate succeed after expiresAt auto-marks EXPIRED and returns 409
	sExp, err := svc.CreateSession(ctx, m1, CreateSessionInput{
		OrderID:          "ord_exp",
		OrderNumber:      "ORD-EXP",
		Amount:           domain.Money{AmountMinor: 500, Currency: "TWD"},
		ExpiresInSeconds: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := svc.Simulate(ctx, sExp.SessionID, SimulateInput{Action: ActionSucceed}); HTTPStatus(err) != 409 {
		t.Fatalf("expected 409 session-expired, got %v", err)
	}
	gotExp, _ := svc.GetSession(ctx, sExp.SessionID)
	if gotExp.Status != string(domain.StatusExpired) {
		t.Fatalf("expected EXPIRED after guard, got %s", gotExp.Status)
	}
}
