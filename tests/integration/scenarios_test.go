package integration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/provider/stripecompat"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/store/sqlite"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

func TestExtendedScenariosWithSQLite(t *testing.T) {
	ctx := context.Background()
	sq, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "scenarios.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = sq.Close() })

	mA := domain.Merchant{
		ID:              "shop-a",
		DisplayName:     "Shop A",
		APIKey:          "key-a",
		WebhookSecret:   "sec-a",
		DefaultCurrency: "TWD",
		ProviderProfile: "standard",
		IsActive:        true,
	}
	mB := domain.Merchant{
		ID:              "shop-b",
		DisplayName:     "Shop B",
		APIKey:          "key-b",
		WebhookSecret:   "sec-b",
		DefaultCurrency: "USD",
		ProviderProfile: "stripe-compat",
		IsActive:        true,
	}
	h := newHarness(t, sq, []domain.Merchant{mA, mB}, "console-secret-123")
	cA := mockpay.NewClient(h.srv.URL, mA.APIKey, mA.WebhookSecret)
	cB := mockpay.NewClient(h.srv.URL, mB.APIKey, mB.WebhookSecret)

	t.Run("multi_merchant_isolation_and_console_auth", func(t *testing.T) {
		// Console requires admin key when configured
		r401 := doJSON(t, http.MethodGet, h.srv.URL+"/api/v1/console/overview", nil, nil)
		if r401.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 without console key, got %d", r401.StatusCode)
		}
		_ = r401.Body.Close()

		r200 := doJSON(t, http.MethodGet, h.srv.URL+"/api/v1/console/overview", map[string]string{
			"X-Console-Admin-Key": "console-secret-123",
		}, nil)
		if r200.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 with console key, got %d", r200.StatusCode)
		}
		_ = r200.Body.Close()

		sA, err := cA.CreateSession(ctx, mockpay.CreateSessionRequest{
			OrderID:     "ord_a_1",
			OrderNumber: "A-1",
			Amount:      mockpay.Money{AmountMinor: 1000, Currency: "TWD"},
			WebhookURL:  h.hookSrv.URL + "/a",
			ReturnURL:   "http://localhost:3000/ret",
		})
		if err != nil {
			t.Fatalf("create sA: %v", err)
		}
		// Merchant B cannot read or refund Merchant A's session
		if _, err := cB.GetSession(ctx, sA.SessionID); err == nil {
			t.Fatal("expected merchant B read on A's session to fail")
		}
		if _, err := cB.CreateRefund(ctx, mockpay.RefundRequest{
			SessionID: sA.SessionID,
			Amount:    mockpay.Money{AmountMinor: 100, Currency: "TWD"},
			Reason:    "unauthorized",
		}); err == nil {
			t.Fatal("expected merchant B refund on A's session to fail")
		}
	})

	t.Run("auth_void_and_partial_refund_failure", func(t *testing.T) {
		h.clearWebhooks()
		sVoid, err := cA.CreateSession(ctx, mockpay.CreateSessionRequest{
			OrderID:       "ord_void",
			OrderNumber:   "V-1",
			Amount:        mockpay.Money{AmountMinor: 2000, Currency: "TWD"},
			CaptureMethod: "manual",
			WebhookURL:    h.hookSrv.URL + "/a",
			ReturnURL:     "http://localhost:3000/ret",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cA.Simulate(ctx, sVoid.SessionID, mockpay.SimulateRequest{Action: "authorize"}); err != nil {
			t.Fatal(err)
		}
		voided, err := cA.VoidSession(ctx, sVoid.SessionID)
		if err != nil || voided.Status != "VOIDED" {
			t.Fatalf("void failed: %+v err=%v", voided, err)
		}

		// Refund simulateFailure emits refund.failed without changing balance
		sRef, err := cA.CreateSession(ctx, mockpay.CreateSessionRequest{
			OrderID:     "ord_rffail",
			OrderNumber: "RF-1",
			Amount:      mockpay.Money{AmountMinor: 1000, Currency: "TWD"},
			WebhookURL:  h.hookSrv.URL + "/a",
			ReturnURL:   "http://localhost:3000/ret",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cA.Simulate(ctx, sRef.SessionID, mockpay.SimulateRequest{Action: "succeed"}); err != nil {
			t.Fatal(err)
		}
		rf, err := cA.CreateRefund(ctx, mockpay.RefundRequest{
			SessionID:       sRef.SessionID,
			Amount:          mockpay.Money{AmountMinor: 400, Currency: "TWD"},
			Reason:          "declined",
			SimulateFailure: true,
		})
		if err != nil || rf.Status != "FAILED" {
			t.Fatalf("expected FAILED refund, got %+v err=%v", rf, err)
		}
		got, _ := cA.GetSession(ctx, sRef.SessionID)
		if got.Status != "SUCCEEDED" || got.RefundedAmount.AmountMinor != 0 {
			t.Fatalf("expected session balance untouched on failed refund, got %+v", got)
		}
	})

	t.Run("atm_and_cvs_async_flows", func(t *testing.T) {
		for _, tc := range []struct {
			issue  string
			expect string
		}{
			{"issue_virtual_account", "atm"},
			{"issue_cvs_code", "cvs"},
		} {
			s, err := cA.CreateSession(ctx, mockpay.CreateSessionRequest{
				OrderID:               "ord_" + tc.expect,
				OrderNumber:           "ASYNC-" + tc.expect,
				Amount:                mockpay.Money{AmountMinor: 850, Currency: "TWD"},
				AllowedPaymentMethods: []string{tc.expect},
				WebhookURL:            h.hookSrv.URL + "/a",
				ReturnURL:             "http://localhost:3000/ret",
			})
			if err != nil {
				t.Fatal(err)
			}
			r1, err := cA.Simulate(ctx, s.SessionID, mockpay.SimulateRequest{Action: tc.issue})
			if err != nil || r1.Session.Status != "AWAITING_ACTION" || r1.Session.PaymentInstruction == nil || r1.Session.PaymentInstruction.Type != tc.expect {
				t.Fatalf("issue %s failed: %+v err=%v", tc.issue, r1, err)
			}
			r2, err := cA.Simulate(ctx, s.SessionID, mockpay.SimulateRequest{Action: "complete_async_payment"})
			if err != nil || r2.Session.Status != "SUCCEEDED" {
				t.Fatalf("complete %s failed: %+v err=%v", tc.issue, r2, err)
			}
		}
	})

	t.Run("fault_injection_corrupt_duplicate_and_retry", func(t *testing.T) {
		h.drainWebhooks(t)
		h.clearWebhooks()

		// Corrupt signature + duplicate delivery count 2
		sFault, err := cA.CreateSession(ctx, mockpay.CreateSessionRequest{
			OrderID:     "ord_fault",
			OrderNumber: "FLT-1",
			Amount:      mockpay.Money{AmountMinor: 300, Currency: "TWD"},
			WebhookURL:  h.hookSrv.URL + "/a",
			ReturnURL:   "http://localhost:3000/ret",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cA.Simulate(ctx, sFault.SessionID, mockpay.SimulateRequest{
			Action:                 "succeed",
			CorruptSignature:       true,
			DuplicateDeliveryCount: 2,
		}); err != nil {
			t.Fatal(err)
		}
		h.drainWebhooks(t)
		hooks := h.getWebhooks()
		if len(hooks) != 2 {
			t.Fatalf("expected 2 duplicate deliveries, got %d", len(hooks))
		}
		if hooks[0].Headers.Get(mockpay.HeaderEventID) != hooks[1].Headers.Get(mockpay.HeaderEventID) {
			t.Fatal("expected duplicate deliveries to share same eventId")
		}
		if _, err := cA.VerifyAndParseWebhook(hooks[0].Body, map[string]string{
			mockpay.HeaderSignature: hooks[0].Headers.Get(mockpay.HeaderSignature),
			mockpay.HeaderEventID:   hooks[0].Headers.Get(mockpay.HeaderEventID),
		}); err == nil {
			t.Fatal("expected corrupted signature to fail SDK verification")
		}

		// Console replay fixes signature and re-delivers cleanly
		dlvs, err := h.svc.ListDeliveries(ctx, store.DeliveryFilter{SessionID: sFault.SessionID})
		if err != nil || len(dlvs.Items) == 0 {
			t.Fatalf("list deliveries failed: %+v err=%v", dlvs, err)
		}
		h.clearWebhooks()
		repResp := doJSON(t, http.MethodPost, h.srv.URL+"/api/v1/console/deliveries/"+dlvs.Items[0].ID+"/replay", map[string]string{
			"X-Console-Admin-Key": "console-secret-123",
		}, nil)
		if repResp.StatusCode != http.StatusAccepted {
			t.Fatalf("console replay expected 202, got %d", repResp.StatusCode)
		}
		_ = repResp.Body.Close()
		h.drainWebhooks(t)
		replayed := h.getWebhooks()
		if len(replayed) != 1 {
			t.Fatalf("expected 1 replayed webhook, got %d", len(replayed))
		}
		if _, err := cA.VerifyAndParseWebhook(replayed[0].Body, map[string]string{
			mockpay.HeaderSignature: replayed[0].Headers.Get(mockpay.HeaderSignature),
			mockpay.HeaderEventID:   replayed[0].Headers.Get(mockpay.HeaderEventID),
		}); err != nil {
			t.Fatalf("expected console-replayed webhook to pass signature check, got %v", err)
		}

		// Retry on 500 -> 200
		h.clearWebhooks()
		var cnt atomic.Int32
		h.mu.Lock()
		h.hookFn = func(w http.ResponseWriter, r *http.Request, body []byte) {
			if cnt.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		}
		h.mu.Unlock()
		sRet, _ := cA.CreateSession(ctx, mockpay.CreateSessionRequest{
			OrderID:     "ord_retry",
			OrderNumber: "RTY-1",
			Amount:      mockpay.Money{AmountMinor: 100, Currency: "TWD"},
			WebhookURL:  h.hookSrv.URL + "/a",
			ReturnURL:   "http://localhost:3000/ret",
		})
		_, _ = cA.Simulate(ctx, sRet.SessionID, mockpay.SimulateRequest{Action: "succeed"})
		h.drainWebhooks(t)
		time.Sleep(15 * time.Millisecond)
		h.drainWebhooks(t)
		if cnt.Load() < 2 {
			t.Fatalf("expected retry to deliver twice, got %d", cnt.Load())
		}
		h.mu.Lock()
		h.hookFn = nil
		h.mu.Unlock()
	})

	t.Run("stripe_compat_provider_profile", func(t *testing.T) {
		h.clearWebhooks()
		resp := doJSON(t, http.MethodPost, h.srv.URL+"/providers/stripe-compat/v1/checkout/sessions", map[string]string{
			"Authorization": "Bearer " + mB.APIKey,
		}, map[string]any{
			"client_reference_id": "sub_001",
			"amount_total":        2900,
			"currency":            "usd",
			"success_url":         "https://saas.example/success",
			"webhook_url":         h.hookSrv.URL + "/stripe",
		})
		if resp.StatusCode != http.StatusCreated {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			t.Fatalf("stripe-compat create failed: status=%d body=%s", resp.StatusCode, string(body))
		}
		var out struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()

		if _, err := cB.Simulate(ctx, out.ID, mockpay.SimulateRequest{Action: "succeed"}); err != nil {
			t.Fatal(err)
		}
		h.drainWebhooks(t)
		hooks := h.getWebhooks()
		if len(hooks) != 1 {
			t.Fatalf("expected 1 stripe webhook, got %d", len(hooks))
		}
		sig := hooks[0].Headers.Get(stripecompat.HeaderSignature)
		if err := mockpay.VerifySignature(mB.WebhookSecret, sig, hooks[0].Body, time.Now(), time.Minute); err != nil {
			t.Fatalf("stripe-compat signature invalid: %v", err)
		}
		var env struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(hooks[0].Body, &env); err != nil || env.Type != "checkout.session.completed" {
			t.Fatalf("unexpected stripe webhook body: %s", string(hooks[0].Body))
		}
	})
}
