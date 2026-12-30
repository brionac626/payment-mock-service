package integration

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/store/memory"
	"github.com/brionac626/payment-mock-service/internal/store/sqlite"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

func TestPayoutEndToEnd(t *testing.T) {
	for _, driver := range []struct {
		name  string
		build func(t *testing.T) store.Store
	}{
		{
			name: "memory",
			build: func(t *testing.T) store.Store {
				return memory.New()
			},
		},
		{
			name: "sqlite",
			build: func(t *testing.T) store.Store {
				st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "payouts.db"))
				if err != nil {
					t.Fatalf("open sqlite: %v", err)
				}
				t.Cleanup(func() { _ = st.Close() })
				return st
			},
		},
	} {
		t.Run(driver.name, func(t *testing.T) {
			runPayoutSuite(t, driver.build(t))
		})
	}
}

func runPayoutSuite(t *testing.T, st store.Store) {
	ctx := context.Background()
	m := domain.Merchant{
		ID:              "bustabit",
		DisplayName:     "Bustabit Demo Casino",
		APIKey:          "bustabit-demo-api-key",
		WebhookSecret:   "bustabit-demo-webhook-secret",
		DefaultCurrency: "USD",
		ProviderProfile: "standard",
		IsActive:        true,
	}
	h := newHarness(t, st, []domain.Merchant{m}, "console-secret")
	client := mockpay.NewClient(h.srv.URL, m.APIKey, m.WebhookSecret)

	// 1. Create payout + Idempotency-Key deduplication
	p1, err := client.CreatePayout(ctx, mockpay.CreatePayoutRequest{
		ReferenceID: "wd_001",
		OrderNumber: "WD-20261230-0001",
		Amount:      mockpay.Money{AmountMinor: 5000, Currency: "USD"},
		Destination: mockpay.PayoutDestination{Type: "bank_account", Label: "Demo Bank ****1234"},
		WebhookURL:  h.hookSrv.URL + "/payout",
		Metadata:    map[string]string{"userId": "usr_1", "direction": "withdraw"},
	}, mockpay.WithIdempotencyKey("idem-wd-001"))
	if err != nil || p1.Status != "PENDING" {
		t.Fatalf("CreatePayout failed: p1=%+v err=%v", p1, err)
	}
	pDup, err := client.CreatePayout(ctx, mockpay.CreatePayoutRequest{
		ReferenceID: "wd_001",
		OrderNumber: "WD-20261230-0001",
		Amount:      mockpay.Money{AmountMinor: 5000, Currency: "USD"},
		Destination: mockpay.PayoutDestination{Type: "bank_account", Label: "Demo Bank ****1234"},
		WebhookURL:  h.hookSrv.URL + "/payout",
	}, mockpay.WithIdempotencyKey("idem-wd-001"))
	if err != nil || pDup.PayoutID != p1.PayoutID {
		t.Fatalf("expected idempotent payout reuse: got=%+v want=%s err=%v", pDup, p1.PayoutID, err)
	}

	// 2. PENDING -> PROCESSING -> SUCCEEDED with real signed webhooks
	h.clearWebhooks()
	simProc, err := client.SimulatePayout(ctx, p1.PayoutID, mockpay.SimulatePayoutRequest{Action: "process"})
	if err != nil || simProc.Payout.Status != "PROCESSING" || simProc.TriggeredEventType != "payout.processing" {
		t.Fatalf("simulate process failed: %+v err=%v", simProc, err)
	}
	h.drainWebhooks(t)
	hooks := h.getWebhooks()
	if len(hooks) != 1 {
		t.Fatalf("expected 1 payout.processing webhook, got %d", len(hooks))
	}
	evtProc, err := client.VerifyAndParsePayoutWebhook(hooks[0].Body, map[string]string{
		mockpay.HeaderSignature: hooks[0].Headers.Get(mockpay.HeaderSignature),
		mockpay.HeaderEventID:   hooks[0].Headers.Get(mockpay.HeaderEventID),
	})
	if err != nil || evtProc.EventType != "payout.processing" || evtProc.PayoutID != p1.PayoutID {
		t.Fatalf("verify payout.processing failed: evt=%+v err=%v", evtProc, err)
	}

	h.clearWebhooks()
	simSucc, err := client.SimulatePayout(ctx, p1.PayoutID, mockpay.SimulatePayoutRequest{Action: "succeed"})
	if err != nil || simSucc.Payout.Status != "SUCCEEDED" || simSucc.TriggeredEventType != "payout.succeeded" {
		t.Fatalf("simulate succeed failed: %+v err=%v", simSucc, err)
	}
	h.drainWebhooks(t)
	hooks = h.getWebhooks()
	if len(hooks) != 1 {
		t.Fatalf("expected 1 payout.succeeded webhook, got %d", len(hooks))
	}
	evtSucc, err := client.VerifyAndParsePayoutWebhook(hooks[0].Body, map[string]string{
		mockpay.HeaderSignature: hooks[0].Headers.Get(mockpay.HeaderSignature),
		mockpay.HeaderEventID:   hooks[0].Headers.Get(mockpay.HeaderEventID),
	})
	if err != nil || evtSucc.EventType != "payout.succeeded" || evtSucc.Amount.AmountMinor != 5000 {
		t.Fatalf("verify payout.succeeded failed: evt=%+v err=%v", evtSucc, err)
	}

	// Terminal payout cannot transition again
	if _, err := client.SimulatePayout(ctx, p1.PayoutID, mockpay.SimulatePayoutRequest{Action: "fail"}); err == nil {
		t.Fatal("expected transition from SUCCEEDED to FAILED to be rejected")
	}

	// 3. PENDING -> FAILED with failureCode & failureReason
	h.clearWebhooks()
	pFail, err := client.CreatePayout(ctx, mockpay.CreatePayoutRequest{
		ReferenceID: "wd_fail",
		OrderNumber: "WD-20261230-0002",
		Amount:      mockpay.Money{AmountMinor: 1500, Currency: "USD"},
		Destination: mockpay.PayoutDestination{Type: "bank_account", Label: "Bad Bank ****9999"},
		WebhookURL:  h.hookSrv.URL + "/payout",
	})
	if err != nil {
		t.Fatalf("create pFail: %v", err)
	}
	simFail, err := client.SimulatePayout(ctx, pFail.PayoutID, mockpay.SimulatePayoutRequest{
		Action:        "fail",
		FailureCode:   "account_closed",
		FailureReason: "收款帳戶已關閉",
	})
	if err != nil || simFail.Payout.Status != "FAILED" || simFail.Payout.FailureCode == nil || *simFail.Payout.FailureCode != "account_closed" {
		t.Fatalf("simulate fail unexpected: %+v err=%v", simFail, err)
	}
	h.drainWebhooks(t)
	hooks = h.getWebhooks()
	if len(hooks) != 1 {
		t.Fatalf("expected 1 payout.failed webhook, got %d", len(hooks))
	}
	evtFail, err := client.VerifyAndParsePayoutWebhook(hooks[0].Body, map[string]string{
		mockpay.HeaderSignature: hooks[0].Headers.Get(mockpay.HeaderSignature),
		mockpay.HeaderEventID:   hooks[0].Headers.Get(mockpay.HeaderEventID),
	})
	if err != nil || evtFail.EventType != "payout.failed" || evtFail.FailureCode == nil || *evtFail.FailureCode != "account_closed" {
		t.Fatalf("verify payout.failed failed: evt=%+v err=%v", evtFail, err)
	}

	// 4. Fault injection: duplicateDeliveryCount=2 + corruptSignature=true, then Console replay re-signs cleanly
	h.clearWebhooks()
	pFault, err := client.CreatePayout(ctx, mockpay.CreatePayoutRequest{
		ReferenceID: "wd_fault",
		OrderNumber: "WD-20261230-0003",
		Amount:      mockpay.Money{AmountMinor: 800, Currency: "USD"},
		Destination: mockpay.PayoutDestination{Type: "bank_account", Label: "Fault Bank ****0000"},
		WebhookURL:  h.hookSrv.URL + "/payout",
	})
	if err != nil {
		t.Fatalf("create pFault: %v", err)
	}
	if _, err := client.SimulatePayout(ctx, pFault.PayoutID, mockpay.SimulatePayoutRequest{
		Action:                 "succeed",
		CorruptSignature:       true,
		DuplicateDeliveryCount: 2,
	}); err != nil {
		t.Fatalf("simulate fault payout: %v", err)
	}
	h.drainWebhooks(t)
	hooks = h.getWebhooks()
	if len(hooks) != 2 {
		t.Fatalf("expected 2 duplicate payout webhooks, got %d", len(hooks))
	}
	if hooks[0].Headers.Get(mockpay.HeaderEventID) != hooks[1].Headers.Get(mockpay.HeaderEventID) {
		t.Fatal("expected duplicate payout deliveries to share same eventId")
	}
	if _, err := client.VerifyAndParsePayoutWebhook(hooks[0].Body, map[string]string{
		mockpay.HeaderSignature: hooks[0].Headers.Get(mockpay.HeaderSignature),
		mockpay.HeaderEventID:   hooks[0].Headers.Get(mockpay.HeaderEventID),
	}); err == nil {
		t.Fatal("expected corrupted signature on payout webhook to fail verification")
	}

	dlvs, err := h.svc.ListDeliveries(ctx, store.DeliveryFilter{PayoutID: pFault.PayoutID})
	if err != nil || len(dlvs.Items) == 0 {
		t.Fatalf("list payout deliveries failed: %+v err=%v", dlvs, err)
	}
	h.clearWebhooks()
	repResp := doJSON(t, http.MethodPost, h.srv.URL+"/api/v1/console/deliveries/"+dlvs.Items[0].ID+"/replay", map[string]string{
		"X-Console-Admin-Key": "console-secret",
	}, nil)
	if repResp.StatusCode != http.StatusAccepted {
		t.Fatalf("console replay expected 202, got %d", repResp.StatusCode)
	}
	_ = repResp.Body.Close()
	h.drainWebhooks(t)
	replayed := h.getWebhooks()
	if len(replayed) != 1 {
		t.Fatalf("expected 1 replayed payout webhook, got %d", len(replayed))
	}
	if _, err := client.VerifyAndParsePayoutWebhook(replayed[0].Body, map[string]string{
		mockpay.HeaderSignature: replayed[0].Headers.Get(mockpay.HeaderSignature),
		mockpay.HeaderEventID:   replayed[0].Headers.Get(mockpay.HeaderEventID),
	}); err != nil {
		t.Fatalf("expected replayed payout webhook to verify cleanly, got %v", err)
	}

	// 5. autoOutcome async dispatch
	h.clearWebhooks()
	pAuto, err := client.CreatePayout(ctx, mockpay.CreatePayoutRequest{
		ReferenceID: "wd_auto",
		OrderNumber: "WD-20261230-0004",
		Amount:      mockpay.Money{AmountMinor: 1200, Currency: "USD"},
		Destination: mockpay.PayoutDestination{Type: "bank_account", Label: "Auto Bank ****4321"},
		WebhookURL:  h.hookSrv.URL + "/payout",
		FaultConfig: &mockpay.FaultConfig{
			AutoOutcome:        "succeeded",
			AutoOutcomeDelayMs: 25,
		},
	})
	if err != nil {
		t.Fatalf("create pAuto: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		got, err := client.GetPayout(ctx, pAuto.PayoutID)
		if err == nil && got.Status == "SUCCEEDED" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	h.drainWebhooks(t)
	gotAuto, err := client.GetPayout(ctx, pAuto.PayoutID)
	if err != nil || gotAuto.Status != "SUCCEEDED" {
		t.Fatalf("expected autoOutcome payout to reach SUCCEEDED, got %+v err=%v", gotAuto, err)
	}
	if len(h.getWebhooks()) == 0 {
		t.Fatal("expected webhook delivered for autoOutcome payout")
	}

	// 6. Console endpoints list payouts and payout detail
	cList := doJSON(t, http.MethodGet, h.srv.URL+"/api/v1/console/payouts", map[string]string{
		"X-Console-Admin-Key": "console-secret",
	}, nil)
	if cList.StatusCode != http.StatusOK {
		t.Fatalf("console list payouts expected 200, got %d", cList.StatusCode)
	}
	_ = cList.Body.Close()

	cDetail := doJSON(t, http.MethodGet, h.srv.URL+"/api/v1/console/payouts/"+p1.PayoutID, map[string]string{
		"X-Console-Admin-Key": "console-secret",
	}, nil)
	if cDetail.StatusCode != http.StatusOK {
		t.Fatalf("console get payout detail expected 200, got %d", cDetail.StatusCode)
	}
	_ = cDetail.Body.Close()
}
