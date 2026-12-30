package memory

import (
	"context"
	"crypto/subtle"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/store"
)

const deliveryLease = 30 * time.Second

type state struct {
	merchants  map[string]domain.Merchant
	sessions   map[string]domain.PaymentSession
	payouts    map[string]domain.Payout
	refunds    map[string]domain.RefundRecord
	deliveries map[string]domain.WebhookDelivery
	attempts   map[string]domain.WebhookAttempt
}

func newState() state {
	return state{
		merchants:  make(map[string]domain.Merchant),
		sessions:   make(map[string]domain.PaymentSession),
		payouts:    make(map[string]domain.Payout),
		refunds:    make(map[string]domain.RefundRecord),
		deliveries: make(map[string]domain.WebhookDelivery),
		attempts:   make(map[string]domain.WebhookAttempt),
	}
}

func (s state) clone() state {
	c := state{
		merchants:  make(map[string]domain.Merchant, len(s.merchants)),
		sessions:   make(map[string]domain.PaymentSession, len(s.sessions)),
		payouts:    make(map[string]domain.Payout, len(s.payouts)),
		refunds:    make(map[string]domain.RefundRecord, len(s.refunds)),
		deliveries: make(map[string]domain.WebhookDelivery, len(s.deliveries)),
		attempts:   make(map[string]domain.WebhookAttempt, len(s.attempts)),
	}
	for k, v := range s.merchants {
		c.merchants[k] = v
	}
	for k, v := range s.sessions {
		c.sessions[k] = cloneSession(v)
	}
	for k, v := range s.payouts {
		c.payouts[k] = clonePayout(v)
	}
	for k, v := range s.refunds {
		c.refunds[k] = v
	}
	for k, v := range s.deliveries {
		c.deliveries[k] = cloneDelivery(v)
	}
	for k, v := range s.attempts {
		c.attempts[k] = cloneAttempt(v)
	}
	return c
}

// Store is an in-memory, race-safe implementation of store.Store with snapshot tx rollback.
type Store struct {
	mu   sync.Mutex
	data state
}

// New constructs an empty in-memory Store.
func New() *Store {
	return &Store{data: newState()}
}

func (s *Store) DriverName() string        { return "memory" }
func (s *Store) Ping(context.Context) error { return nil }
func (s *Store) Close() error              { return nil }

func (s *Store) WithTx(ctx context.Context, fn func(tx store.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	snap := s.data.clone()
	tx := &memTx{s: &snap}
	if err := fn(tx); err != nil {
		return err
	}
	s.data = snap
	return nil
}

func (s *Store) UpsertMerchant(_ context.Context, m domain.Merchant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, existing := range s.data.merchants {
		if id != m.ID && existing.APIKey == m.APIKey {
			return store.ErrConflict
		}
	}
	now := time.Now().UTC()
	if existing, ok := s.data.merchants[m.ID]; ok {
		m.CreatedAt = existing.CreatedAt
	} else if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	s.data.merchants[m.ID] = m
	return nil
}

func (s *Store) ListMerchants(_ context.Context) ([]domain.Merchant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Merchant, 0, len(s.data.merchants))
	for _, m := range s.data.merchants {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Store) GetMerchantByID(_ context.Context, id string) (domain.Merchant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.data.merchants[id]
	if !ok {
		return domain.Merchant{}, store.ErrNotFound
	}
	return m, nil
}

func (s *Store) GetMerchantByAPIKey(_ context.Context, apiKey string) (domain.Merchant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if apiKey == "" {
		return domain.Merchant{}, store.ErrNotFound
	}
	var matched domain.Merchant
	found := false
	keyBytes := []byte(apiKey)
	for _, m := range s.data.merchants {
		if !m.IsActive {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(m.APIKey), keyBytes) == 1 {
			matched = m
			found = true
		}
	}
	if !found {
		return domain.Merchant{}, store.ErrNotFound
	}
	return matched, nil
}

func (s *Store) GetSession(_ context.Context, sessionID string) (domain.PaymentSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.data.sessions[sessionID]
	if !ok {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return cloneSession(sess), nil
}

func (s *Store) ListSessions(_ context.Context, filter store.SessionFilter) (store.SessionPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)
	q := strings.ToLower(strings.TrimSpace(filter.OrderQuery))

	matched := make([]domain.PaymentSession, 0)
	for _, sess := range s.data.sessions {
		if filter.MerchantID != "" && sess.MerchantID != filter.MerchantID {
			continue
		}
		if filter.Status != "" && string(sess.Status) != filter.Status {
			continue
		}
		if q != "" {
			if !strings.Contains(strings.ToLower(sess.OrderID), q) &&
				!strings.Contains(strings.ToLower(sess.OrderNumber), q) &&
				!strings.Contains(strings.ToLower(sess.SessionID), q) {
				continue
			}
		}
		matched = append(matched, cloneSession(sess))
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].CreatedAt.Equal(matched[j].CreatedAt) {
			return matched[i].SessionID > matched[j].SessionID
		}
		return matched[i].CreatedAt.After(matched[j].CreatedAt)
	})
	total := len(matched)
	start := (page - 1) * pageSize
	if start >= total {
		return store.SessionPage{Items: []domain.PaymentSession{}, Page: page, PageSize: pageSize, TotalItems: total}, nil
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return store.SessionPage{Items: matched[start:end], Page: page, PageSize: pageSize, TotalItems: total}, nil
}

func (s *Store) ListRefundsBySession(_ context.Context, sessionID string) ([]domain.RefundRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.RefundRecord, 0)
	for _, r := range s.data.refunds {
		if r.SessionID == sessionID {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].RefundID > out[j].RefundID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (s *Store) GetPayout(_ context.Context, payoutID string) (domain.Payout, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.data.payouts[payoutID]
	if !ok {
		return domain.Payout{}, store.ErrNotFound
	}
	return clonePayout(p), nil
}

func (s *Store) ListPayouts(_ context.Context, filter store.PayoutFilter) (store.PayoutPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)
	q := strings.ToLower(strings.TrimSpace(filter.ReferenceQuery))

	matched := make([]domain.Payout, 0)
	for _, p := range s.data.payouts {
		if filter.MerchantID != "" && p.MerchantID != filter.MerchantID {
			continue
		}
		if filter.Status != "" && string(p.Status) != filter.Status {
			continue
		}
		if q != "" {
			if !strings.Contains(strings.ToLower(p.ReferenceID), q) &&
				!strings.Contains(strings.ToLower(p.OrderNumber), q) &&
				!strings.Contains(strings.ToLower(p.PayoutID), q) {
				continue
			}
		}
		matched = append(matched, clonePayout(p))
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].CreatedAt.Equal(matched[j].CreatedAt) {
			return matched[i].PayoutID > matched[j].PayoutID
		}
		return matched[i].CreatedAt.After(matched[j].CreatedAt)
	})
	total := len(matched)
	start := (page - 1) * pageSize
	if start >= total {
		return store.PayoutPage{Items: []domain.Payout{}, Page: page, PageSize: pageSize, TotalItems: total}, nil
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return store.PayoutPage{Items: matched[start:end], Page: page, PageSize: pageSize, TotalItems: total}, nil
}

func (s *Store) ListWebhookAttemptsByPayout(_ context.Context, payoutID string) ([]domain.WebhookAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.WebhookAttempt, 0)
	for _, a := range s.data.attempts {
		if a.PayoutID == payoutID {
			out = append(out, cloneAttempt(a))
		}
	}
	sortAttempts(out)
	return out, nil
}

func (s *Store) ListWebhookDeliveries(_ context.Context, filter store.DeliveryFilter) (store.DeliveryPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)

	matched := make([]domain.WebhookDelivery, 0)
	for _, d := range s.data.deliveries {
		if filter.MerchantID != "" && d.MerchantID != filter.MerchantID {
			continue
		}
		if filter.SessionID != "" && d.SessionID != filter.SessionID {
			continue
		}
		if filter.PayoutID != "" && d.PayoutID != filter.PayoutID {
			continue
		}
		if filter.Status != "" && string(d.Status) != filter.Status {
			continue
		}
		if filter.EventType != "" && d.EventType != filter.EventType {
			continue
		}
		matched = append(matched, cloneDelivery(d))
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].CreatedAt.Equal(matched[j].CreatedAt) {
			return matched[i].ID > matched[j].ID
		}
		return matched[i].CreatedAt.After(matched[j].CreatedAt)
	})
	total := len(matched)
	start := (page - 1) * pageSize
	if start >= total {
		return store.DeliveryPage{Items: []domain.WebhookDelivery{}, Page: page, PageSize: pageSize, TotalItems: total}, nil
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return store.DeliveryPage{Items: matched[start:end], Page: page, PageSize: pageSize, TotalItems: total}, nil
}

func (s *Store) GetWebhookDelivery(_ context.Context, deliveryID string) (domain.WebhookDelivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data.deliveries[deliveryID]
	if !ok {
		return domain.WebhookDelivery{}, store.ErrNotFound
	}
	return cloneDelivery(d), nil
}

func (s *Store) ListWebhookAttemptsBySession(_ context.Context, sessionID string) ([]domain.WebhookAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.WebhookAttempt, 0)
	for _, a := range s.data.attempts {
		if a.SessionID == sessionID {
			out = append(out, cloneAttempt(a))
		}
	}
	sortAttempts(out)
	return out, nil
}

func (s *Store) ListWebhookAttemptsByDelivery(_ context.Context, deliveryID string) ([]domain.WebhookAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.WebhookAttempt, 0)
	for _, a := range s.data.attempts {
		if a.DeliveryID == deliveryID {
			out = append(out, cloneAttempt(a))
		}
	}
	sortAttempts(out)
	return out, nil
}

func (s *Store) GetOverviewStats(_ context.Context) (store.OverviewStats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := store.OverviewStats{
		TotalMerchants:   len(s.data.merchants),
		TotalSessions:    len(s.data.sessions),
		SessionsByStatus: make(map[string]int),
		TotalPayouts:     len(s.data.payouts),
		PayoutsByStatus:  make(map[string]int),
	}
	for _, sess := range s.data.sessions {
		stats.SessionsByStatus[string(sess.Status)]++
	}
	for _, p := range s.data.payouts {
		stats.PayoutsByStatus[string(p.Status)]++
	}
	for _, d := range s.data.deliveries {
		switch d.Status {
		case domain.DeliveryPending:
			stats.PendingDeliveries++
		case domain.DeliveryDelivered:
			stats.DeliveredDeliveries++
		case domain.DeliveryDeadLetter:
			stats.DeadLetterCount++
		}
	}
	return stats, nil
}

type memTx struct {
	s *state
}

func (t *memTx) GetMerchantByID(_ context.Context, id string) (domain.Merchant, error) {
	m, ok := t.s.merchants[id]
	if !ok {
		return domain.Merchant{}, store.ErrNotFound
	}
	return m, nil
}

func (t *memTx) GetSessionForUpdate(_ context.Context, sessionID string) (domain.PaymentSession, error) {
	sess, ok := t.s.sessions[sessionID]
	if !ok {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return cloneSession(sess), nil
}

func (t *memTx) GetSessionByIdempotencyKey(_ context.Context, merchantID, key string) (domain.PaymentSession, error) {
	if key == "" {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	for _, sess := range t.s.sessions {
		if sess.MerchantID == merchantID && sess.IdempotencyKey == key {
			return cloneSession(sess), nil
		}
	}
	return domain.PaymentSession{}, store.ErrNotFound
}

func (t *memTx) CreateSession(_ context.Context, sess domain.PaymentSession) (domain.PaymentSession, error) {
	if _, exists := t.s.sessions[sess.SessionID]; exists {
		return domain.PaymentSession{}, store.ErrConflict
	}
	if sess.IdempotencyKey != "" {
		for _, existing := range t.s.sessions {
			if existing.MerchantID == sess.MerchantID && existing.IdempotencyKey == sess.IdempotencyKey {
				return domain.PaymentSession{}, store.ErrConflict
			}
		}
	}
	now := time.Now().UTC()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	sess.UpdatedAt = now
	t.s.sessions[sess.SessionID] = cloneSession(sess)
	return cloneSession(sess), nil
}

func (t *memTx) UpdateSession(_ context.Context, sess domain.PaymentSession) (domain.PaymentSession, error) {
	if _, exists := t.s.sessions[sess.SessionID]; !exists {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	sess.UpdatedAt = time.Now().UTC()
	t.s.sessions[sess.SessionID] = cloneSession(sess)
	return cloneSession(sess), nil
}

func (t *memTx) GetPayoutForUpdate(_ context.Context, payoutID string) (domain.Payout, error) {
	p, ok := t.s.payouts[payoutID]
	if !ok {
		return domain.Payout{}, store.ErrNotFound
	}
	return clonePayout(p), nil
}

func (t *memTx) GetPayoutByIdempotencyKey(_ context.Context, merchantID, key string) (domain.Payout, error) {
	if key == "" {
		return domain.Payout{}, store.ErrNotFound
	}
	for _, p := range t.s.payouts {
		if p.MerchantID == merchantID && p.IdempotencyKey == key {
			return clonePayout(p), nil
		}
	}
	return domain.Payout{}, store.ErrNotFound
}

func (t *memTx) CreatePayout(_ context.Context, p domain.Payout) (domain.Payout, error) {
	if _, exists := t.s.payouts[p.PayoutID]; exists {
		return domain.Payout{}, store.ErrConflict
	}
	if p.IdempotencyKey != "" {
		for _, existing := range t.s.payouts {
			if existing.MerchantID == p.MerchantID && existing.IdempotencyKey == p.IdempotencyKey {
				return domain.Payout{}, store.ErrConflict
			}
		}
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	t.s.payouts[p.PayoutID] = clonePayout(p)
	return clonePayout(p), nil
}

func (t *memTx) UpdatePayout(_ context.Context, p domain.Payout) (domain.Payout, error) {
	if _, exists := t.s.payouts[p.PayoutID]; !exists {
		return domain.Payout{}, store.ErrNotFound
	}
	p.UpdatedAt = time.Now().UTC()
	t.s.payouts[p.PayoutID] = clonePayout(p)
	return clonePayout(p), nil
}

func (t *memTx) CreateRefund(_ context.Context, r domain.RefundRecord) (domain.RefundRecord, error) {
	if _, exists := t.s.refunds[r.RefundID]; exists {
		return domain.RefundRecord{}, store.ErrConflict
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	t.s.refunds[r.RefundID] = r
	return r, nil
}

func (t *memTx) EnqueueWebhookDelivery(_ context.Context, d domain.WebhookDelivery) (domain.WebhookDelivery, error) {
	if _, exists := t.s.deliveries[d.ID]; exists {
		return domain.WebhookDelivery{}, store.ErrConflict
	}
	now := time.Now().UTC()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	if d.NextAttemptAt.IsZero() {
		d.NextAttemptAt = now
	}
	d.UpdatedAt = now
	t.s.deliveries[d.ID] = cloneDelivery(d)
	return cloneDelivery(d), nil
}

func (t *memTx) ClaimDueDeliveries(_ context.Context, now time.Time, limit int) ([]domain.WebhookDelivery, error) {
	if limit <= 0 {
		limit = 20
	}
	due := make([]domain.WebhookDelivery, 0)
	for _, d := range t.s.deliveries {
		if d.Status == domain.DeliveryPending && !d.NextAttemptAt.After(now) {
			due = append(due, d)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if due[i].NextAttemptAt.Equal(due[j].NextAttemptAt) {
			return due[i].ID < due[j].ID
		}
		return due[i].NextAttemptAt.Before(due[j].NextAttemptAt)
	})
	if len(due) > limit {
		due = due[:limit]
	}
	out := make([]domain.WebhookDelivery, 0, len(due))
	for _, d := range due {
		leased := cloneDelivery(d)
		leased.NextAttemptAt = now.Add(deliveryLease)
		leased.UpdatedAt = now
		t.s.deliveries[d.ID] = leased
		out = append(out, cloneDelivery(d))
	}
	return out, nil
}

func (t *memTx) UpdateDeliveryResult(_ context.Context, d domain.WebhookDelivery) error {
	if _, exists := t.s.deliveries[d.ID]; !exists {
		return store.ErrNotFound
	}
	d.UpdatedAt = time.Now().UTC()
	t.s.deliveries[d.ID] = cloneDelivery(d)
	return nil
}

func (t *memTx) InsertWebhookAttempt(_ context.Context, a domain.WebhookAttempt) error {
	if a.DeliveredAt.IsZero() {
		a.DeliveredAt = time.Now().UTC()
	}
	t.s.attempts[a.ID] = cloneAttempt(a)
	return nil
}

func (t *memTx) ListExpiredSessionsForUpdate(_ context.Context, now time.Time, limit int) ([]domain.PaymentSession, error) {
	if limit <= 0 {
		limit = 20
	}
	out := make([]domain.PaymentSession, 0)
	for _, sess := range t.s.sessions {
		if domain.IsOpenForPayment(sess.Status) && !sess.ExpiresAt.After(now) {
			out = append(out, cloneSession(sess))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExpiresAt.Before(out[j].ExpiresAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func sortAttempts(out []domain.WebhookAttempt) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].DeliveredAt.Equal(out[j].DeliveredAt) {
			return out[i].AttemptNumber > out[j].AttemptNumber
		}
		return out[i].DeliveredAt.After(out[j].DeliveredAt)
	})
}

func cloneSession(s domain.PaymentSession) domain.PaymentSession {
	if s.AllowedPaymentMethods != nil {
		cp := make([]domain.PaymentMethod, len(s.AllowedPaymentMethods))
		copy(cp, s.AllowedPaymentMethods)
		s.AllowedPaymentMethods = cp
	}
	if s.Metadata != nil {
		cp := make(map[string]string, len(s.Metadata))
		for k, v := range s.Metadata {
			cp[k] = v
		}
		s.Metadata = cp
	}
	if s.PaymentInstruction != nil {
		pi := *s.PaymentInstruction
		s.PaymentInstruction = &pi
	}
	if s.FailureCode != nil {
		v := *s.FailureCode
		s.FailureCode = &v
	}
	if s.FailureReason != nil {
		v := *s.FailureReason
		s.FailureReason = &v
	}
	if s.LastEventID != nil {
		v := *s.LastEventID
		s.LastEventID = &v
	}
	if s.LastEventType != nil {
		v := *s.LastEventType
		s.LastEventType = &v
	}
	if s.LastEventPayload != nil {
		cp := make([]byte, len(s.LastEventPayload))
		copy(cp, s.LastEventPayload)
		s.LastEventPayload = cp
	}
	return s
}

func clonePayout(p domain.Payout) domain.Payout {
	if p.Metadata != nil {
		cp := make(map[string]string, len(p.Metadata))
		for k, v := range p.Metadata {
			cp[k] = v
		}
		p.Metadata = cp
	}
	if p.FailureCode != nil {
		v := *p.FailureCode
		p.FailureCode = &v
	}
	if p.FailureReason != nil {
		v := *p.FailureReason
		p.FailureReason = &v
	}
	if p.LastEventID != nil {
		v := *p.LastEventID
		p.LastEventID = &v
	}
	if p.LastEventType != nil {
		v := *p.LastEventType
		p.LastEventType = &v
	}
	if p.LastEventPayload != nil {
		cp := make([]byte, len(p.LastEventPayload))
		copy(cp, p.LastEventPayload)
		p.LastEventPayload = cp
	}
	return p
}

func cloneDelivery(d domain.WebhookDelivery) domain.WebhookDelivery {
	if d.Payload != nil {
		cp := make([]byte, len(d.Payload))
		copy(cp, d.Payload)
		d.Payload = cp
	}
	if d.LastHTTPStatus != nil {
		v := *d.LastHTTPStatus
		d.LastHTTPStatus = &v
	}
	if d.LastError != nil {
		v := *d.LastError
		d.LastError = &v
	}
	return d
}

func cloneAttempt(a domain.WebhookAttempt) domain.WebhookAttempt {
	if a.RequestHeaders != nil {
		cp := make(map[string]string, len(a.RequestHeaders))
		for k, v := range a.RequestHeaders {
			cp[k] = v
		}
		a.RequestHeaders = cp
	}
	if a.HTTPStatus != nil {
		v := *a.HTTPStatus
		a.HTTPStatus = &v
	}
	if a.ResponseBodySnippet != nil {
		v := *a.ResponseBodySnippet
		a.ResponseBodySnippet = &v
	}
	if a.ErrorMessage != nil {
		v := *a.ErrorMessage
		a.ErrorMessage = &v
	}
	return a
}
