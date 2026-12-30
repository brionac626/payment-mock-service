package mockpay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client is a zero-dependency HTTP client and webhook verifier for payment-mock-service.
type Client struct {
	baseURL       string
	publicBaseURL string
	apiKey        string
	webhookSecret string
	maxSkew       time.Duration
	httpClient    *http.Client
	now           func() time.Time
}

// Option customizes a Client instance.
type Option func(*Client)

// WithPublicBaseURL rewrites returned CheckoutURL prefixes when baseURL uses an internal container hostname.
func WithPublicBaseURL(publicBaseURL string) Option {
	return func(c *Client) {
		if strings.TrimSpace(publicBaseURL) != "" {
			c.publicBaseURL = strings.TrimRight(strings.TrimSpace(publicBaseURL), "/")
		}
	}
}

// WithHTTPClient supplies a custom *http.Client.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithMaxSkew overrides the allowed clock skew / replay window for webhook verification.
func WithMaxSkew(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.maxSkew = d
		}
	}
}

// WithClock overrides the clock function used during webhook verification (useful for tests).
func WithClock(fn func() time.Time) Option {
	return func(c *Client) {
		if fn != nil {
			c.now = fn
		}
	}
}

// RequestOption customizes a single HTTP request made by Client.
type RequestOption func(http.Header)

// WithIdempotencyKey attaches an Idempotency-Key header to CreateSession requests.
func WithIdempotencyKey(key string) RequestOption {
	return func(h http.Header) {
		if strings.TrimSpace(key) != "" {
			h.Set(HeaderIdempotencyKey, strings.TrimSpace(key))
		}
	}
}

// NewClient constructs a Client targeting baseURL with merchant credentials.
func NewClient(baseURL, apiKey, webhookSecret string, opts ...Option) *Client {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	c := &Client{
		baseURL:       trimmed,
		publicBaseURL: trimmed,
		apiKey:        apiKey,
		webhookSecret: webhookSecret,
		maxSkew:       5 * time.Minute,
		httpClient:    &http.Client{Timeout: 10 * time.Second},
		now:           time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// APIError wraps a non-2xx RFC 7807 response from payment-mock-service.
type APIError struct {
	StatusCode int
	Problem    *ProblemDetail
	RawBody    string
}

func (e *APIError) Error() string {
	if e.Problem != nil && e.Problem.Detail != "" {
		return fmt.Sprintf("payment-mock returned %d: %s", e.StatusCode, e.Problem.Detail)
	}
	return fmt.Sprintf("payment-mock returned %d: %s", e.StatusCode, e.RawBody)
}

func (c *Client) CreateSession(ctx context.Context, req CreateSessionRequest, opts ...RequestOption) (Session, error) {
	var out Session
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions", true, req, &out, http.StatusCreated, opts...); err != nil {
		return Session{}, err
	}
	out.CheckoutURL = c.rewriteCheckoutURL(out.CheckoutURL)
	return out, nil
}

func (c *Client) GetSession(ctx context.Context, sessionID string) (Session, error) {
	var out Session
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/sessions/"+url.PathEscape(sessionID), true, nil, &out, http.StatusOK); err != nil {
		return Session{}, err
	}
	out.CheckoutURL = c.rewriteCheckoutURL(out.CheckoutURL)
	return out, nil
}

func (c *Client) ListSessions(ctx context.Context, status, orderQuery string, page, pageSize int) (ListSessionsResponse, error) {
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if orderQuery != "" {
		q.Set("orderQuery", orderQuery)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if pageSize > 0 {
		q.Set("pageSize", strconv.Itoa(pageSize))
	}
	path := "/api/v1/sessions"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out ListSessionsResponse
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &out, http.StatusOK); err != nil {
		return ListSessionsResponse{}, err
	}
	for i := range out.Items {
		out.Items[i].CheckoutURL = c.rewriteCheckoutURL(out.Items[i].CheckoutURL)
	}
	return out, nil
}

func (c *Client) CaptureSession(ctx context.Context, sessionID string, req CaptureRequest) (Session, error) {
	var out Session
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/capture", true, req, &out, http.StatusOK); err != nil {
		return Session{}, err
	}
	out.CheckoutURL = c.rewriteCheckoutURL(out.CheckoutURL)
	return out, nil
}

func (c *Client) VoidSession(ctx context.Context, sessionID string) (Session, error) {
	var out Session
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/void", true, nil, &out, http.StatusOK); err != nil {
		return Session{}, err
	}
	out.CheckoutURL = c.rewriteCheckoutURL(out.CheckoutURL)
	return out, nil
}

func (c *Client) CreateRefund(ctx context.Context, req RefundRequest) (RefundRecord, error) {
	var out RefundRecord
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/refunds", true, req, &out, http.StatusAccepted); err != nil {
		return RefundRecord{}, err
	}
	return out, nil
}

func (c *Client) Simulate(ctx context.Context, sessionID string, req SimulateRequest) (SimulateResponse, error) {
	var out SimulateResponse
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/simulate", false, req, &out, http.StatusOK); err != nil {
		return SimulateResponse{}, err
	}
	out.Session.CheckoutURL = c.rewriteCheckoutURL(out.Session.CheckoutURL)
	return out, nil
}

// VerifyAndParseWebhook verifies standard HMAC-SHA256 headers and decodes the webhook JSON payload.
func (c *Client) VerifyAndParseWebhook(rawBody []byte, headers map[string]string) (WebhookEvent, error) {
	sigHeader := headerLookup(headers, HeaderSignature)
	eventIDHeader := headerLookup(headers, HeaderEventID)
	if eventIDHeader == "" {
		return WebhookEvent{}, errors.New("missing X-Payment-Event-Id header")
	}
	if err := VerifySignature(c.webhookSecret, sigHeader, rawBody, c.now(), c.maxSkew); err != nil {
		return WebhookEvent{}, err
	}

	var evt WebhookEvent
	if err := json.Unmarshal(rawBody, &evt); err != nil {
		return WebhookEvent{}, fmt.Errorf("decode webhook payload: %w", err)
	}
	if evt.EventID == "" {
		evt.EventID = eventIDHeader
	} else if evt.EventID != eventIDHeader {
		return WebhookEvent{}, errors.New("event id header does not match payload")
	}
	if evt.OrderID == "" || evt.EventType == "" || evt.SessionID == "" {
		return WebhookEvent{}, errors.New("missing required webhook event fields")
	}
	return evt, nil
}

// CreatePayout creates an outbound payout (withdrawal) via POST /api/v1/payouts.
func (c *Client) CreatePayout(ctx context.Context, req CreatePayoutRequest, opts ...RequestOption) (Payout, error) {
	var out Payout
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/payouts", true, req, &out, http.StatusCreated, opts...); err != nil {
		return Payout{}, err
	}
	return out, nil
}

// GetPayout retrieves a payout owned by the authenticated merchant.
func (c *Client) GetPayout(ctx context.Context, payoutID string) (Payout, error) {
	var out Payout
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/payouts/"+url.PathEscape(payoutID), true, nil, &out, http.StatusOK); err != nil {
		return Payout{}, err
	}
	return out, nil
}

// ListPayouts retrieves paginated payouts owned by the authenticated merchant.
func (c *Client) ListPayouts(ctx context.Context, status, referenceQuery string, page, pageSize int) (ListPayoutsResponse, error) {
	q := url.Values{}
	if status != "" {
		q.Set("status", status)
	}
	if referenceQuery != "" {
		q.Set("referenceQuery", referenceQuery)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if pageSize > 0 {
		q.Set("pageSize", strconv.Itoa(pageSize))
	}
	path := "/api/v1/payouts"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var out ListPayoutsResponse
	if err := c.doJSON(ctx, http.MethodGet, path, true, nil, &out, http.StatusOK); err != nil {
		return ListPayoutsResponse{}, err
	}
	return out, nil
}

// SimulatePayout triggers a simulated payout state transition via POST /api/v1/payouts/:payoutId/simulate.
func (c *Client) SimulatePayout(ctx context.Context, payoutID string, req SimulatePayoutRequest) (SimulatePayoutResponse, error) {
	var out SimulatePayoutResponse
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/payouts/"+url.PathEscape(payoutID)+"/simulate", false, req, &out, http.StatusOK); err != nil {
		return SimulatePayoutResponse{}, err
	}
	return out, nil
}

// VerifyAndParsePayoutWebhook verifies standard HMAC-SHA256 headers and decodes a payout webhook payload.
func (c *Client) VerifyAndParsePayoutWebhook(rawBody []byte, headers map[string]string) (PayoutWebhookEvent, error) {
	sigHeader := headerLookup(headers, HeaderSignature)
	eventIDHeader := headerLookup(headers, HeaderEventID)
	if eventIDHeader == "" {
		return PayoutWebhookEvent{}, errors.New("missing X-Payment-Event-Id header")
	}
	if err := VerifySignature(c.webhookSecret, sigHeader, rawBody, c.now(), c.maxSkew); err != nil {
		return PayoutWebhookEvent{}, err
	}

	var evt PayoutWebhookEvent
	if err := json.Unmarshal(rawBody, &evt); err != nil {
		return PayoutWebhookEvent{}, fmt.Errorf("decode payout webhook payload: %w", err)
	}
	if evt.EventID == "" {
		evt.EventID = eventIDHeader
	} else if evt.EventID != eventIDHeader {
		return PayoutWebhookEvent{}, errors.New("event id header does not match payload")
	}
	if evt.PayoutID == "" || evt.ReferenceID == "" || evt.EventType == "" {
		return PayoutWebhookEvent{}, errors.New("missing required payout webhook event fields")
	}
	return evt, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, auth bool, body any, dst any, wantStatus int, opts ...RequestOption) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		reader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth && c.apiKey != "" {
		req.Header.Set(HeaderAPIKey, c.apiKey)
	}
	for _, opt := range opts {
		if opt != nil {
			opt(req.Header)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != wantStatus && !(wantStatus == http.StatusAccepted && resp.StatusCode == http.StatusOK) {
		apiErr := &APIError{StatusCode: resp.StatusCode, RawBody: string(respBody)}
		var prob ProblemDetail
		if json.Unmarshal(respBody, &prob) == nil && prob.Status != 0 {
			apiErr.Problem = &prob
		}
		return apiErr
	}
	if dst != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, dst); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

func (c *Client) rewriteCheckoutURL(raw string) string {
	if strings.HasPrefix(raw, c.baseURL) && c.publicBaseURL != c.baseURL {
		return c.publicBaseURL + strings.TrimPrefix(raw, c.baseURL)
	}
	return raw
}

func headerLookup(headers map[string]string, target string) string {
	for k, v := range headers {
		if strings.EqualFold(k, target) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
