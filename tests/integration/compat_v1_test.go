package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/httpapi"
	"github.com/brionac626/payment-mock-service/internal/provider"
	"github.com/brionac626/payment-mock-service/internal/provider/standard"
	"github.com/brionac626/payment-mock-service/internal/provider/stripecompat"
	"github.com/brionac626/payment-mock-service/internal/service"
	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/store/memory"
	"github.com/brionac626/payment-mock-service/internal/webhook"
	"github.com/brionac626/payment-mock-service/pkg/mockpay"
)

type capturedWebhook struct {
	Headers http.Header
	Body    []byte
}

type harness struct {
	srv     *httptest.Server
	store   store.Store
	disp    *webhook.Dispatcher
	svc     *service.Service
	hookSrv *httptest.Server

	mu       sync.Mutex
	webhooks []capturedWebhook
	hookFn   func(w http.ResponseWriter, r *http.Request, body []byte)
}

func newHarness(t *testing.T, st store.Store, merchants []domain.Merchant, consoleAdminKey string) *harness {
	t.Helper()
	if st == nil {
		st = memory.New()
	}
	ctx := context.Background()
	for _, m := range merchants {
		if err := st.UpsertMerchant(ctx, m); err != nil {
			t.Fatalf("seed merchant %s: %v", m.ID, err)
		}
	}

	h := &harness{store: st}
	h.hookSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.webhooks = append(h.webhooks, capturedWebhook{
			Headers: r.Header.Clone(),
			Body:    body,
		})
		fn := h.hookFn
		h.mu.Unlock()
		if fn != nil {
			fn(w, r, body)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"received":true}`))
	}))

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := provider.NewRegistry()
	reg.Register(standard.New())
	reg.Register(stripecompat.New())

	h.disp = webhook.NewDispatcher(st, reg, webhook.Config{
		RetryDelays:  []time.Duration{5 * time.Millisecond, 10 * time.Millisecond},
		PollInterval: 50 * time.Millisecond,
		Logger:       logger,
	})

	h.svc = service.NewService(st, reg, h.disp, service.Config{
		PublicBaseURL: "http://localhost:8081",
		MaxAttempts:   3,
		Logger:        logger,
	})

	e := httpapi.NewServer(h.svc, st, reg, httpapi.ServerConfig{
		ServiceVersion:              "0.1.0",
		ProblemTypeBaseURL:          "https://payment-mock.local/problems",
		CORSAllowedOrigins:          []string{"*"},
		ConsoleAdminKey:             consoleAdminKey,
		ConsoleAllowUnauthenticated: consoleAdminKey == "",
		Logger:                      logger,
	})
	h.srv = httptest.NewServer(e)

	// Re-point PublicBaseURL? ServiceDTO uses configured PublicBaseURL; keep consistent via WithPublicBaseURL in client tests.
	t.Cleanup(func() {
		h.svc.Close()
		h.srv.Close()
		h.hookSrv.Close()
	})
	return h
}

func (h *harness) drainWebhooks(t *testing.T) {
	t.Helper()
	if _, err := h.disp.ProcessDueOnce(context.Background()); err != nil {
		t.Fatalf("ProcessDueOnce failed: %v", err)
	}
}

func (h *harness) getWebhooks() []capturedWebhook {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedWebhook, len(h.webhooks))
	copy(out, h.webhooks)
	return out
}

func (h *harness) clearWebhooks() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.webhooks = nil
}

func doJSON(t *testing.T, method, url string, headers map[string]string, body any) *http.Response {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal json: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http %s %s: %v", method, url, err)
	}
	return resp
}

// TestCommerceBackendV1Compatibility verifies 100% wire compatibility with commerce-backend's payment-mock adapter.
func TestCommerceBackendV1Compatibility(t *testing.T) {
	const (
		apiKey = "dev-merchant-api-key"
		secret = "dev-webhook-hmac-secret"
	)
	h := newHarness(t, nil, []domain.Merchant{{
		ID:              "default",
		DisplayName:     "Atelier Nord",
		APIKey:          apiKey,
		WebhookSecret:   secret,
		DefaultCurrency: "TWD",
		ProviderProfile: "standard",
		Branding:        domain.MerchantBranding{DisplayName: "Atelier Nord", AccentColor: "#0e7490"},
		IsActive:        true,
	}}, "")

	// 1. Probes
	for _, p := range []string{"/healthz", "/readyz"} {
		resp := doJSON(t, http.MethodGet, h.srv.URL+p, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d", p, resp.StatusCode)
		}
		_ = resp.Body.Close()
	}

	// 2. Unauthorized returns RFC 7807 application/problem+json
	unauth := doJSON(t, http.MethodPost, h.srv.URL+"/api/v1/sessions", map[string]string{
		mockpay.HeaderAPIKey: "wrong",
	}, map[string]any{})
	if unauth.StatusCode != http.StatusUnauthorized || !strings.Contains(unauth.Header.Get("Content-Type"), "application/problem+json") {
		t.Fatalf("expected 401 problem+json, got status=%d ct=%q", unauth.StatusCode, unauth.Header.Get("Content-Type"))
	}
	_ = unauth.Body.Close()

	// 3. Create session via v1 payload
	client := mockpay.NewClient(h.srv.URL, apiKey, secret)
	ctx := context.Background()
	sess, err := client.CreateSession(ctx, mockpay.CreateSessionRequest{
		OrderID:          "019b1234-5678-7000-8000-000000000001",
		OrderNumber:      "ORD-20261230-0001",
		Amount:           mockpay.Money{AmountMinor: 1760, Currency: "TWD"},
		WebhookURL:       h.hookSrv.URL + "/api/v1/webhooks/payment",
		ReturnURL:        "http://localhost:3000/checkout/result?orderId=019b1234-5678-7000-8000-000000000001",
		ExpiresInSeconds: 900,
	})
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if sess.Status != "PENDING" || !strings.HasPrefix(sess.SessionID, "ps_") {
		t.Fatalf("unexpected session: %+v", sess)
	}

	// 4. Checkout HTML page renders order number and brand name
	htmlResp, err := http.Get(h.srv.URL + "/checkout/" + sess.SessionID)
	if err != nil {
		t.Fatalf("GET checkout html: %v", err)
	}
	htmlBytes, _ := io.ReadAll(htmlResp.Body)
	_ = htmlResp.Body.Close()
	if htmlResp.StatusCode != http.StatusOK || !strings.Contains(string(htmlBytes), sess.OrderNumber) || !strings.Contains(string(htmlBytes), "Atelier Nord") {
		t.Fatalf("checkout HTML invalid: status=%d", htmlResp.StatusCode)
	}

	// 5. Simulate succeed + verify HMAC-SHA256 webhook
	sim, err := client.Simulate(ctx, sess.SessionID, mockpay.SimulateRequest{Action: "succeed"})
	if err != nil || sim.TriggeredEventType != "payment.succeeded" || sim.Session.Status != "SUCCEEDED" {
		t.Fatalf("Simulate succeed failed: %+v err=%v", sim, err)
	}
	h.drainWebhooks(t)

	hooks := h.getWebhooks()
	if len(hooks) != 1 {
		t.Fatalf("expected 1 webhook, got %d", len(hooks))
	}
	evt, err := client.VerifyAndParseWebhook(hooks[0].Body, map[string]string{
		mockpay.HeaderSignature: hooks[0].Headers.Get(mockpay.HeaderSignature),
		mockpay.HeaderEventID:   hooks[0].Headers.Get(mockpay.HeaderEventID),
	})
	if err != nil || evt.EventType != "payment.succeeded" || evt.OrderID != sess.OrderID || evt.Amount.AmountMinor != 1760 {
		t.Fatalf("webhook verification failed: evt=%+v err=%v", evt, err)
	}

	// 6. Replay webhook sends identical eventId
	if _, err := client.Simulate(ctx, sess.SessionID, mockpay.SimulateRequest{Action: "replay_webhook"}); err != nil {
		t.Fatalf("replay_webhook failed: %v", err)
	}
	h.drainWebhooks(t)
	hooks = h.getWebhooks()
	if len(hooks) != 2 || hooks[1].Headers.Get(mockpay.HeaderEventID) != hooks[0].Headers.Get(mockpay.HeaderEventID) {
		t.Fatalf("expected identical eventId on replay, got %d hooks", len(hooks))
	}

	// 7. GetSession exposes webhookAttempts
	fetched, err := client.GetSession(ctx, sess.SessionID)
	if err != nil || len(fetched.WebhookAttempts) != 2 {
		t.Fatalf("expected 2 webhook attempts, got %+v err=%v", fetched.WebhookAttempts, err)
	}

	// 8. Full refund returns 202 and consistent SUCCEEDED status + emits refund.succeeded
	ref, err := client.CreateRefund(ctx, mockpay.RefundRequest{
		SessionID: sess.SessionID,
		Amount:    mockpay.Money{AmountMinor: 1760, Currency: "TWD"},
		Reason:    "buyer return",
	})
	if err != nil || ref.Status != "SUCCEEDED" {
		t.Fatalf("CreateRefund failed: ref=%+v err=%v", ref, err)
	}
	h.drainWebhooks(t)
	hooks = h.getWebhooks()
	if len(hooks) != 3 {
		t.Fatalf("expected 3 webhooks after refund, got %d", len(hooks))
	}
	refEvt, err := client.VerifyAndParseWebhook(hooks[2].Body, map[string]string{
		mockpay.HeaderSignature: hooks[2].Headers.Get(mockpay.HeaderSignature),
		mockpay.HeaderEventID:   hooks[2].Headers.Get(mockpay.HeaderEventID),
	})
	if err != nil || refEvt.EventType != "refund.succeeded" {
		t.Fatalf("refund webhook verification failed: evt=%+v err=%v", refEvt, err)
	}

	// 9. Failure and expire actions
	for _, tc := range []struct {
		action string
		status string
		event  string
	}{
		{"fail_insufficient_funds", "FAILED", "payment.failed"},
		{"fail_3ds", "FAILED", "payment.failed"},
		{"expire", "EXPIRED", "payment.expired"},
	} {
		s, err := client.CreateSession(ctx, mockpay.CreateSessionRequest{
			OrderID:     "ord_" + tc.action,
			OrderNumber: "ORD-" + tc.action,
			Amount:      mockpay.Money{AmountMinor: 500, Currency: "TWD"},
			WebhookURL:  h.hookSrv.URL + "/hook",
			ReturnURL:   "http://localhost:3000/return",
		})
		if err != nil {
			t.Fatalf("create %s: %v", tc.action, err)
		}
		res, err := client.Simulate(ctx, s.SessionID, mockpay.SimulateRequest{Action: tc.action})
		if err != nil || res.Session.Status != tc.status || res.TriggeredEventType != tc.event {
			t.Fatalf("simulate %s failed: res=%+v err=%v", tc.action, res, err)
		}
	}
}
