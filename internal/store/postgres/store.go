package postgres

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/brionac626/payment-mock-service/db"
	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/store"
)

const deliveryLease = 30 * time.Second

// Store implements store.Store backed by PostgreSQL (pgx/v5) with row-level locks.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects to PostgreSQL, verifies connectivity, and runs embedded goose migrations.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse postgres url: %w", err)
	}
	cfg.MaxConns = 25
	cfg.MinConns = 2
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pgx pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if err := db.MigratePostgres(ctx, pool); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate postgres: %w", err)
	}
	return &Store{pool: pool}, nil
}

func (s *Store) DriverName() string             { return "postgres" }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
func (s *Store) Close() error                   { s.pool.Close(); return nil }

func (s *Store) WithTx(ctx context.Context, fn func(tx store.Tx) error) error {
	pgTx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin postgres tx: %w", err)
	}
	defer func() { _ = pgTx.Rollback(ctx) }()

	if err := fn(&pgxTx{tx: pgTx}); err != nil {
		return err
	}
	if err := pgTx.Commit(ctx); err != nil {
		return fmt.Errorf("commit postgres tx: %w", err)
	}
	return nil
}

func (s *Store) UpsertMerchant(ctx context.Context, m domain.Merchant) error {
	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	brandingRaw, _ := json.Marshal(m.Branding)
	faultRaw, _ := json.Marshal(m.DefaultFault)

	_, err := s.pool.Exec(ctx, `
		INSERT INTO merchants (
			id, display_name, api_key, webhook_secret, default_webhook_url,
			default_return_url, default_currency, provider_profile,
			branding_json, fault_config_json, is_active, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT(id) DO UPDATE SET
			display_name = EXCLUDED.display_name,
			api_key = EXCLUDED.api_key,
			webhook_secret = EXCLUDED.webhook_secret,
			default_webhook_url = EXCLUDED.default_webhook_url,
			default_return_url = EXCLUDED.default_return_url,
			default_currency = EXCLUDED.default_currency,
			provider_profile = EXCLUDED.provider_profile,
			branding_json = EXCLUDED.branding_json,
			fault_config_json = EXCLUDED.fault_config_json,
			is_active = EXCLUDED.is_active,
			updated_at = EXCLUDED.updated_at
	`, m.ID, m.DisplayName, m.APIKey, m.WebhookSecret, m.DefaultWebhookURL,
		m.DefaultReturnURL, m.DefaultCurrency, m.ProviderProfile,
		brandingRaw, faultRaw, m.IsActive, m.CreatedAt, m.UpdatedAt)
	if err != nil {
		if isUniqueErr(err) {
			return store.ErrConflict
		}
		return fmt.Errorf("upsert merchant: %w", err)
	}
	return nil
}

func (s *Store) ListMerchants(ctx context.Context) ([]domain.Merchant, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, display_name, api_key, webhook_secret, default_webhook_url,
		       default_return_url, default_currency, provider_profile,
		       branding_json, fault_config_json, is_active, created_at, updated_at
		FROM merchants
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.Merchant, 0)
	for rows.Next() {
		m, err := scanMerchant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) GetMerchantByID(ctx context.Context, id string) (domain.Merchant, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, display_name, api_key, webhook_secret, default_webhook_url,
		       default_return_url, default_currency, provider_profile,
		       branding_json, fault_config_json, is_active, created_at, updated_at
		FROM merchants WHERE id = $1
	`, id)
	m, err := scanMerchant(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Merchant{}, store.ErrNotFound
	}
	return m, err
}

func (s *Store) GetMerchantByAPIKey(ctx context.Context, apiKey string) (domain.Merchant, error) {
	if apiKey == "" {
		return domain.Merchant{}, store.ErrNotFound
	}
	merchants, err := s.ListMerchants(ctx)
	if err != nil {
		return domain.Merchant{}, err
	}
	var matched domain.Merchant
	found := false
	keyBytes := []byte(apiKey)
	for _, m := range merchants {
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

func (s *Store) GetSession(ctx context.Context, sessionID string) (domain.PaymentSession, error) {
	row := s.pool.QueryRow(ctx, sessionSelectCols+" FROM payment_sessions WHERE session_id = $1", sessionID)
	sess, err := scanSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return sess, err
}

func (s *Store) ListSessions(ctx context.Context, filter store.SessionFilter) (store.SessionPage, error) {
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)

	var where []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if filter.MerchantID != "" {
		where = append(where, "merchant_id = "+addArg(filter.MerchantID))
	}
	if filter.Status != "" {
		where = append(where, "status = "+addArg(filter.Status))
	}
	if q := strings.TrimSpace(filter.OrderQuery); q != "" {
		p := addArg("%" + q + "%")
		where = append(where, fmt.Sprintf("(order_id ILIKE %s OR order_number ILIKE %s OR session_id ILIKE %s)", p, p, p))
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.pool.QueryRow(ctx, "SELECT COUNT(*)::int FROM payment_sessions"+whereSQL, args...).Scan(&total); err != nil {
		return store.SessionPage{}, err
	}

	limitP := addArg(pageSize)
	offsetP := addArg((page - 1) * pageSize)
	rows, err := s.pool.Query(ctx, sessionSelectCols+" FROM payment_sessions"+whereSQL+fmt.Sprintf(" ORDER BY created_at DESC, session_id DESC LIMIT %s OFFSET %s", limitP, offsetP), args...)
	if err != nil {
		return store.SessionPage{}, err
	}
	defer rows.Close()

	items := make([]domain.PaymentSession, 0)
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return store.SessionPage{}, err
		}
		items = append(items, sess)
	}
	return store.SessionPage{Items: items, Page: page, PageSize: pageSize, TotalItems: total}, rows.Err()
}

func (s *Store) ListRefundsBySession(ctx context.Context, sessionID string) ([]domain.RefundRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT refund_id, session_id, merchant_id, status, amount_minor, TRIM(currency), reason, created_at
		FROM refund_records
		WHERE session_id = $1
		ORDER BY created_at DESC, refund_id DESC
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.RefundRecord, 0)
	for rows.Next() {
		var r domain.RefundRecord
		var st string
		if err := rows.Scan(&r.RefundID, &r.SessionID, &r.MerchantID, &st, &r.AmountMinor, &r.Currency, &r.Reason, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Status = domain.RefundStatus(st)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetPayout(ctx context.Context, payoutID string) (domain.Payout, error) {
	row := s.pool.QueryRow(ctx, payoutSelectCols+" FROM payouts WHERE payout_id = $1", payoutID)
	p, err := scanPayout(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Payout{}, store.ErrNotFound
	}
	return p, err
}

func (s *Store) ListPayouts(ctx context.Context, filter store.PayoutFilter) (store.PayoutPage, error) {
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)

	var where []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if filter.MerchantID != "" {
		where = append(where, "merchant_id = "+addArg(filter.MerchantID))
	}
	if filter.Status != "" {
		where = append(where, "status = "+addArg(filter.Status))
	}
	if q := strings.TrimSpace(filter.ReferenceQuery); q != "" {
		p := addArg("%" + q + "%")
		where = append(where, fmt.Sprintf("(reference_id ILIKE %s OR order_number ILIKE %s OR payout_id ILIKE %s)", p, p, p))
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.pool.QueryRow(ctx, "SELECT COUNT(*)::int FROM payouts"+whereSQL, args...).Scan(&total); err != nil {
		return store.PayoutPage{}, err
	}

	limitP := addArg(pageSize)
	offsetP := addArg((page - 1) * pageSize)
	rows, err := s.pool.Query(ctx, payoutSelectCols+" FROM payouts"+whereSQL+fmt.Sprintf(" ORDER BY created_at DESC, payout_id DESC LIMIT %s OFFSET %s", limitP, offsetP), args...)
	if err != nil {
		return store.PayoutPage{}, err
	}
	defer rows.Close()

	items := make([]domain.Payout, 0)
	for rows.Next() {
		p, err := scanPayout(rows)
		if err != nil {
			return store.PayoutPage{}, err
		}
		items = append(items, p)
	}
	return store.PayoutPage{Items: items, Page: page, PageSize: pageSize, TotalItems: total}, rows.Err()
}

func (s *Store) ListWebhookAttemptsByPayout(ctx context.Context, payoutID string) ([]domain.WebhookAttempt, error) {
	rows, err := s.pool.Query(ctx, attemptSelectCols+" FROM webhook_attempts WHERE payout_id = $1 ORDER BY delivered_at DESC, attempt_number DESC", payoutID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttempts(rows)
}

func (s *Store) ListWebhookDeliveries(ctx context.Context, filter store.DeliveryFilter) (store.DeliveryPage, error) {
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)

	var where []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if filter.MerchantID != "" {
		where = append(where, "merchant_id = "+addArg(filter.MerchantID))
	}
	if filter.SessionID != "" {
		where = append(where, "session_id = "+addArg(filter.SessionID))
	}
	if filter.PayoutID != "" {
		where = append(where, "payout_id = "+addArg(filter.PayoutID))
	}
	if filter.Status != "" {
		where = append(where, "status = "+addArg(filter.Status))
	}
	if filter.EventType != "" {
		where = append(where, "event_type = "+addArg(filter.EventType))
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.pool.QueryRow(ctx, "SELECT COUNT(*)::int FROM webhook_deliveries"+whereSQL, args...).Scan(&total); err != nil {
		return store.DeliveryPage{}, err
	}

	limitP := addArg(pageSize)
	offsetP := addArg((page - 1) * pageSize)
	rows, err := s.pool.Query(ctx, deliverySelectCols+" FROM webhook_deliveries"+whereSQL+fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT %s OFFSET %s", limitP, offsetP), args...)
	if err != nil {
		return store.DeliveryPage{}, err
	}
	defer rows.Close()

	items := make([]domain.WebhookDelivery, 0)
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return store.DeliveryPage{}, err
		}
		items = append(items, d)
	}
	return store.DeliveryPage{Items: items, Page: page, PageSize: pageSize, TotalItems: total}, rows.Err()
}

func (s *Store) GetWebhookDelivery(ctx context.Context, deliveryID string) (domain.WebhookDelivery, error) {
	row := s.pool.QueryRow(ctx, deliverySelectCols+" FROM webhook_deliveries WHERE id = $1", deliveryID)
	d, err := scanDelivery(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.WebhookDelivery{}, store.ErrNotFound
	}
	return d, err
}

func (s *Store) ListWebhookAttemptsBySession(ctx context.Context, sessionID string) ([]domain.WebhookAttempt, error) {
	rows, err := s.pool.Query(ctx, attemptSelectCols+" FROM webhook_attempts WHERE session_id = $1 ORDER BY delivered_at DESC, attempt_number DESC", sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttempts(rows)
}

func (s *Store) ListWebhookAttemptsByDelivery(ctx context.Context, deliveryID string) ([]domain.WebhookAttempt, error) {
	rows, err := s.pool.Query(ctx, attemptSelectCols+" FROM webhook_attempts WHERE delivery_id = $1 ORDER BY delivered_at DESC, attempt_number DESC", deliveryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAttempts(rows)
}

func (s *Store) GetOverviewStats(ctx context.Context) (store.OverviewStats, error) {
	stats := store.OverviewStats{
		SessionsByStatus: make(map[string]int),
		PayoutsByStatus:  make(map[string]int),
	}
	if err := s.pool.QueryRow(ctx, "SELECT COUNT(*)::int FROM merchants").Scan(&stats.TotalMerchants); err != nil {
		return store.OverviewStats{}, err
	}
	rows, err := s.pool.Query(ctx, "SELECT status, COUNT(*)::int FROM payment_sessions GROUP BY status")
	if err != nil {
		return store.OverviewStats{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var cnt int
		if err := rows.Scan(&st, &cnt); err != nil {
			return store.OverviewStats{}, err
		}
		stats.SessionsByStatus[st] = cnt
		stats.TotalSessions += cnt
	}
	if err := rows.Err(); err != nil {
		return store.OverviewStats{}, err
	}
	pRows, err := s.pool.Query(ctx, "SELECT status, COUNT(*)::int FROM payouts GROUP BY status")
	if err != nil {
		return store.OverviewStats{}, err
	}
	defer pRows.Close()
	for pRows.Next() {
		var st string
		var cnt int
		if err := pRows.Scan(&st, &cnt); err != nil {
			return store.OverviewStats{}, err
		}
		stats.PayoutsByStatus[st] = cnt
		stats.TotalPayouts += cnt
	}
	if err := pRows.Err(); err != nil {
		return store.OverviewStats{}, err
	}
	dRows, err := s.pool.Query(ctx, "SELECT status, COUNT(*)::int FROM webhook_deliveries GROUP BY status")
	if err != nil {
		return store.OverviewStats{}, err
	}
	defer dRows.Close()
	for dRows.Next() {
		var st string
		var cnt int
		if err := dRows.Scan(&st, &cnt); err != nil {
			return store.OverviewStats{}, err
		}
		switch domain.DeliveryStatus(st) {
		case domain.DeliveryPending:
			stats.PendingDeliveries = cnt
		case domain.DeliveryDelivered:
			stats.DeliveredDeliveries = cnt
		case domain.DeliveryDeadLetter:
			stats.DeadLetterCount = cnt
		}
	}
	return stats, dRows.Err()
}

type pgxTx struct {
	tx pgx.Tx
}

func (t *pgxTx) GetMerchantByID(ctx context.Context, id string) (domain.Merchant, error) {
	row := t.tx.QueryRow(ctx, `
		SELECT id, display_name, api_key, webhook_secret, default_webhook_url,
		       default_return_url, default_currency, provider_profile,
		       branding_json, fault_config_json, is_active, created_at, updated_at
		FROM merchants WHERE id = $1
	`, id)
	m, err := scanMerchant(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Merchant{}, store.ErrNotFound
	}
	return m, err
}

func (t *pgxTx) GetSessionForUpdate(ctx context.Context, sessionID string) (domain.PaymentSession, error) {
	row := t.tx.QueryRow(ctx, sessionSelectCols+" FROM payment_sessions WHERE session_id = $1 FOR UPDATE", sessionID)
	sess, err := scanSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return sess, err
}

func (t *pgxTx) GetSessionByIdempotencyKey(ctx context.Context, merchantID, key string) (domain.PaymentSession, error) {
	if key == "" {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	row := t.tx.QueryRow(ctx, sessionSelectCols+" FROM payment_sessions WHERE merchant_id = $1 AND idempotency_key = $2", merchantID, key)
	sess, err := scanSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return sess, err
}

func (t *pgxTx) CreateSession(ctx context.Context, sess domain.PaymentSession) (domain.PaymentSession, error) {
	now := time.Now().UTC()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	sess.UpdatedAt = now
	allowedRaw, _ := json.Marshal(sess.AllowedPaymentMethods)
	custRaw, _ := json.Marshal(sess.Customer)
	meta := sess.Metadata
	if meta == nil {
		meta = map[string]string{}
	}
	metaRaw, _ := json.Marshal(meta)
	var instrRaw []byte
	if sess.PaymentInstruction != nil {
		instrRaw, _ = json.Marshal(sess.PaymentInstruction)
	}
	faultRaw, _ := json.Marshal(sess.FaultConfig)
	var idemPtr *string
	if sess.IdempotencyKey != "" {
		idem := sess.IdempotencyKey
		idemPtr = &idem
	}
	contentType := sess.LastEventContentType
	if contentType == "" {
		contentType = "application/json"
	}

	_, err := t.tx.Exec(ctx, `
		INSERT INTO payment_sessions (
			session_id, merchant_id, provider_profile, idempotency_key, order_id, order_number,
			status, amount_minor, captured_amount_minor, refunded_amount_minor, currency,
			capture_method, payment_method, allowed_payment_methods_json, webhook_url, return_url,
			customer_json, metadata_json, payment_instruction_json, fault_config_json,
			failure_code, failure_reason, last_event_id, last_event_type, last_event_payload,
			last_event_content_type, expires_at, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29)
	`, sess.SessionID, sess.MerchantID, sess.ProviderProfile, idemPtr, sess.OrderID, sess.OrderNumber,
		string(sess.Status), sess.AmountMinor, sess.CapturedAmountMinor, sess.RefundedAmountMinor, sess.Currency,
		string(sess.CaptureMethod), string(sess.PaymentMethod), allowedRaw, sess.WebhookURL, sess.ReturnURL,
		custRaw, metaRaw, nullableBytes(instrRaw), faultRaw,
		sess.FailureCode, sess.FailureReason, sess.LastEventID, sess.LastEventType, sess.LastEventPayload,
		contentType, sess.ExpiresAt, sess.CreatedAt, sess.UpdatedAt)
	if err != nil {
		if isUniqueErr(err) {
			return domain.PaymentSession{}, store.ErrConflict
		}
		return domain.PaymentSession{}, fmt.Errorf("insert session: %w", err)
	}
	return sess, nil
}

func (t *pgxTx) UpdateSession(ctx context.Context, sess domain.PaymentSession) (domain.PaymentSession, error) {
	sess.UpdatedAt = time.Now().UTC()
	var instrRaw []byte
	if sess.PaymentInstruction != nil {
		instrRaw, _ = json.Marshal(sess.PaymentInstruction)
	}
	faultRaw, _ := json.Marshal(sess.FaultConfig)
	contentType := sess.LastEventContentType
	if contentType == "" {
		contentType = "application/json"
	}

	tag, err := t.tx.Exec(ctx, `
		UPDATE payment_sessions SET
			status = $1, captured_amount_minor = $2, refunded_amount_minor = $3,
			payment_method = $4, payment_instruction_json = $5, fault_config_json = $6,
			failure_code = $7, failure_reason = $8, last_event_id = $9, last_event_type = $10,
			last_event_payload = $11, last_event_content_type = $12, updated_at = $13
		WHERE session_id = $14
	`, string(sess.Status), sess.CapturedAmountMinor, sess.RefundedAmountMinor,
		string(sess.PaymentMethod), nullableBytes(instrRaw), faultRaw,
		sess.FailureCode, sess.FailureReason, sess.LastEventID, sess.LastEventType,
		sess.LastEventPayload, contentType, sess.UpdatedAt, sess.SessionID)
	if err != nil {
		return domain.PaymentSession{}, fmt.Errorf("update session: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return sess, nil
}

func (t *pgxTx) GetPayoutForUpdate(ctx context.Context, payoutID string) (domain.Payout, error) {
	row := t.tx.QueryRow(ctx, payoutSelectCols+" FROM payouts WHERE payout_id = $1 FOR UPDATE", payoutID)
	p, err := scanPayout(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Payout{}, store.ErrNotFound
	}
	return p, err
}

func (t *pgxTx) GetPayoutByIdempotencyKey(ctx context.Context, merchantID, key string) (domain.Payout, error) {
	if key == "" {
		return domain.Payout{}, store.ErrNotFound
	}
	row := t.tx.QueryRow(ctx, payoutSelectCols+" FROM payouts WHERE merchant_id = $1 AND idempotency_key = $2", merchantID, key)
	p, err := scanPayout(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Payout{}, store.ErrNotFound
	}
	return p, err
}

func (t *pgxTx) CreatePayout(ctx context.Context, p domain.Payout) (domain.Payout, error) {
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	destRaw, _ := json.Marshal(p.Destination)
	meta := p.Metadata
	if meta == nil {
		meta = map[string]string{}
	}
	metaRaw, _ := json.Marshal(meta)
	faultRaw, _ := json.Marshal(p.FaultConfig)
	contentType := p.LastEventContentType
	if contentType == "" {
		contentType = "application/json"
	}

	_, err := t.tx.Exec(ctx, `
		INSERT INTO payouts (
			payout_id, merchant_id, provider_profile, idempotency_key, reference_id, order_number,
			status, amount_minor, currency, destination_json, webhook_url, metadata_json, fault_config_json,
			failure_code, failure_reason, last_event_id, last_event_type, last_event_payload,
			last_event_content_type, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)
	`, p.PayoutID, p.MerchantID, p.ProviderProfile, nullableString(p.IdempotencyKey), p.ReferenceID, p.OrderNumber,
		string(p.Status), p.AmountMinor, p.Currency, destRaw, p.WebhookURL, metaRaw, faultRaw,
		p.FailureCode, p.FailureReason, p.LastEventID, p.LastEventType, p.LastEventPayload,
		contentType, p.CreatedAt, p.UpdatedAt)
	if err != nil {
		if isUniqueErr(err) {
			return domain.Payout{}, store.ErrConflict
		}
		return domain.Payout{}, fmt.Errorf("insert payout: %w", err)
	}
	return p, nil
}

func (t *pgxTx) UpdatePayout(ctx context.Context, p domain.Payout) (domain.Payout, error) {
	p.UpdatedAt = time.Now().UTC()
	faultRaw, _ := json.Marshal(p.FaultConfig)
	contentType := p.LastEventContentType
	if contentType == "" {
		contentType = "application/json"
	}

	tag, err := t.tx.Exec(ctx, `
		UPDATE payouts SET
			status = $1, fault_config_json = $2, failure_code = $3, failure_reason = $4,
			last_event_id = $5, last_event_type = $6, last_event_payload = $7,
			last_event_content_type = $8, updated_at = $9
		WHERE payout_id = $10
	`, string(p.Status), faultRaw, p.FailureCode, p.FailureReason,
		p.LastEventID, p.LastEventType, p.LastEventPayload,
		contentType, p.UpdatedAt, p.PayoutID)
	if err != nil {
		return domain.Payout{}, fmt.Errorf("update payout: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.Payout{}, store.ErrNotFound
	}
	return p, nil
}

func (t *pgxTx) CreateRefund(ctx context.Context, r domain.RefundRecord) (domain.RefundRecord, error) {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	_, err := t.tx.Exec(ctx, `
		INSERT INTO refund_records (refund_id, session_id, merchant_id, status, amount_minor, currency, reason, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
	`, r.RefundID, r.SessionID, r.MerchantID, string(r.Status), r.AmountMinor, r.Currency, r.Reason, r.CreatedAt)
	if err != nil {
		if isUniqueErr(err) {
			return domain.RefundRecord{}, store.ErrConflict
		}
		return domain.RefundRecord{}, err
	}
	return r, nil
}

func (t *pgxTx) EnqueueWebhookDelivery(ctx context.Context, d domain.WebhookDelivery) (domain.WebhookDelivery, error) {
	now := time.Now().UTC()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	if d.NextAttemptAt.IsZero() {
		d.NextAttemptAt = now
	}
	d.UpdatedAt = now
	_, err := t.tx.Exec(ctx, `
		INSERT INTO webhook_deliveries (
			id, session_id, payout_id, merchant_id, provider_profile, event_id, event_type,
			target_url, content_type, payload, corrupt_signature, status, attempts,
			max_attempts, next_attempt_at, last_http_status, last_error, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)
	`, d.ID, nullableString(d.SessionID), nullableString(d.PayoutID), d.MerchantID, d.ProviderProfile, d.EventID, d.EventType,
		d.TargetURL, d.ContentType, d.Payload, d.CorruptSignature, string(d.Status), d.Attempts,
		d.MaxAttempts, d.NextAttemptAt, d.LastHTTPStatus, d.LastError, d.CreatedAt, d.UpdatedAt)
	if err != nil {
		if isUniqueErr(err) {
			return domain.WebhookDelivery{}, store.ErrConflict
		}
		return domain.WebhookDelivery{}, err
	}
	return d, nil
}

func (t *pgxTx) ClaimDueDeliveries(ctx context.Context, now time.Time, limit int) ([]domain.WebhookDelivery, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := t.tx.Query(ctx, deliverySelectCols+`
		FROM webhook_deliveries
		WHERE status = $1 AND next_attempt_at <= $2
		ORDER BY next_attempt_at ASC, id ASC
		LIMIT $3
		FOR UPDATE SKIP LOCKED
	`, string(domain.DeliveryPending), now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.WebhookDelivery, 0)
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	leaseUntil := now.Add(deliveryLease)
	for _, d := range out {
		if _, err := t.tx.Exec(ctx, `
			UPDATE webhook_deliveries SET next_attempt_at = $1, updated_at = $2 WHERE id = $3
		`, leaseUntil, now, d.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (t *pgxTx) UpdateDeliveryResult(ctx context.Context, d domain.WebhookDelivery) error {
	d.UpdatedAt = time.Now().UTC()
	tag, err := t.tx.Exec(ctx, `
		UPDATE webhook_deliveries SET
			status = $1, attempts = $2, next_attempt_at = $3, last_http_status = $4, last_error = $5, updated_at = $6
		WHERE id = $7
	`, string(d.Status), d.Attempts, d.NextAttemptAt, d.LastHTTPStatus, d.LastError, d.UpdatedAt, d.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t *pgxTx) InsertWebhookAttempt(ctx context.Context, a domain.WebhookAttempt) error {
	if a.DeliveredAt.IsZero() {
		a.DeliveredAt = time.Now().UTC()
	}
	headers := a.RequestHeaders
	if headers == nil {
		headers = map[string]string{}
	}
	headersRaw, _ := json.Marshal(headers)
	_, err := t.tx.Exec(ctx, `
		INSERT INTO webhook_attempts (
			id, delivery_id, session_id, payout_id, event_id, event_type, attempt_number,
			request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
	`, a.ID, a.DeliveryID, nullableString(a.SessionID), nullableString(a.PayoutID), a.EventID, a.EventType, a.AttemptNumber,
		headersRaw, a.HTTPStatus, a.ResponseBodySnippet, a.LatencyMs, a.ErrorMessage, a.DeliveredAt)
	return err
}

func (t *pgxTx) ListExpiredSessionsForUpdate(ctx context.Context, now time.Time, limit int) ([]domain.PaymentSession, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := t.tx.Query(ctx, sessionSelectCols+`
		FROM payment_sessions
		WHERE status IN ($1, $2) AND expires_at <= $3
		ORDER BY expires_at ASC
		LIMIT $4
		FOR UPDATE SKIP LOCKED
	`, string(domain.StatusPending), string(domain.StatusAwaitingAction), now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]domain.PaymentSession, 0)
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

const sessionSelectCols = `SELECT session_id, merchant_id, provider_profile, COALESCE(idempotency_key, ''), order_id, order_number,
	status, amount_minor, captured_amount_minor, refunded_amount_minor, TRIM(currency),
	capture_method, payment_method, allowed_payment_methods_json, webhook_url, return_url,
	customer_json, metadata_json, payment_instruction_json, fault_config_json,
	failure_code, failure_reason, last_event_id, last_event_type, last_event_payload,
	last_event_content_type, expires_at, created_at, updated_at`

const payoutSelectCols = `SELECT payout_id, merchant_id, provider_profile, COALESCE(idempotency_key, ''), reference_id, order_number,
	status, amount_minor, TRIM(currency), destination_json, webhook_url, metadata_json, fault_config_json,
	failure_code, failure_reason, last_event_id, last_event_type, last_event_payload,
	last_event_content_type, created_at, updated_at`

const deliverySelectCols = `SELECT id, session_id, payout_id, merchant_id, provider_profile, event_id, event_type,
	target_url, content_type, payload, corrupt_signature, status, attempts,
	max_attempts, next_attempt_at, last_http_status, last_error, created_at, updated_at`

const attemptSelectCols = `SELECT id, delivery_id, session_id, payout_id, event_id, event_type, attempt_number,
	request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at`

func scanMerchant(sc scanner) (domain.Merchant, error) {
	var m domain.Merchant
	var brandingRaw, faultRaw []byte
	if err := sc.Scan(
		&m.ID, &m.DisplayName, &m.APIKey, &m.WebhookSecret, &m.DefaultWebhookURL,
		&m.DefaultReturnURL, &m.DefaultCurrency, &m.ProviderProfile,
		&brandingRaw, &faultRaw, &m.IsActive, &m.CreatedAt, &m.UpdatedAt,
	); err != nil {
		return domain.Merchant{}, err
	}
	_ = json.Unmarshal(brandingRaw, &m.Branding)
	_ = json.Unmarshal(faultRaw, &m.DefaultFault)
	return m, nil
}

func scanSession(sc scanner) (domain.PaymentSession, error) {
	var s domain.PaymentSession
	var statusRaw, captureRaw, methodRaw string
	var allowedRaw, custRaw, metaRaw, instrRaw, faultRaw []byte
	if err := sc.Scan(
		&s.SessionID, &s.MerchantID, &s.ProviderProfile, &s.IdempotencyKey, &s.OrderID, &s.OrderNumber,
		&statusRaw, &s.AmountMinor, &s.CapturedAmountMinor, &s.RefundedAmountMinor, &s.Currency,
		&captureRaw, &methodRaw, &allowedRaw, &s.WebhookURL, &s.ReturnURL,
		&custRaw, &metaRaw, &instrRaw, &faultRaw,
		&s.FailureCode, &s.FailureReason, &s.LastEventID, &s.LastEventType, &s.LastEventPayload,
		&s.LastEventContentType, &s.ExpiresAt, &s.CreatedAt, &s.UpdatedAt,
	); err != nil {
		return domain.PaymentSession{}, err
	}
	s.Status = domain.SessionStatus(statusRaw)
	s.CaptureMethod = domain.CaptureMethod(captureRaw)
	s.PaymentMethod = domain.PaymentMethod(methodRaw)
	_ = json.Unmarshal(allowedRaw, &s.AllowedPaymentMethods)
	_ = json.Unmarshal(custRaw, &s.Customer)
	s.Metadata = map[string]string{}
	_ = json.Unmarshal(metaRaw, &s.Metadata)
	if len(instrRaw) > 0 {
		var pi domain.PaymentInstruction
		if json.Unmarshal(instrRaw, &pi) == nil {
			s.PaymentInstruction = &pi
		}
	}
	_ = json.Unmarshal(faultRaw, &s.FaultConfig)
	return s, nil
}

func scanPayout(sc scanner) (domain.Payout, error) {
	var p domain.Payout
	var statusRaw string
	var destRaw, metaRaw, faultRaw []byte
	if err := sc.Scan(
		&p.PayoutID, &p.MerchantID, &p.ProviderProfile, &p.IdempotencyKey, &p.ReferenceID, &p.OrderNumber,
		&statusRaw, &p.AmountMinor, &p.Currency, &destRaw, &p.WebhookURL, &metaRaw, &faultRaw,
		&p.FailureCode, &p.FailureReason, &p.LastEventID, &p.LastEventType, &p.LastEventPayload,
		&p.LastEventContentType, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return domain.Payout{}, err
	}
	p.Status = domain.PayoutStatus(statusRaw)
	_ = json.Unmarshal(destRaw, &p.Destination)
	p.Metadata = map[string]string{}
	_ = json.Unmarshal(metaRaw, &p.Metadata)
	_ = json.Unmarshal(faultRaw, &p.FaultConfig)
	return p, nil
}

func scanDelivery(sc scanner) (domain.WebhookDelivery, error) {
	var d domain.WebhookDelivery
	var sessID, payoutID *string
	var statusRaw string
	if err := sc.Scan(
		&d.ID, &sessID, &payoutID, &d.MerchantID, &d.ProviderProfile, &d.EventID, &d.EventType,
		&d.TargetURL, &d.ContentType, &d.Payload, &d.CorruptSignature, &statusRaw, &d.Attempts,
		&d.MaxAttempts, &d.NextAttemptAt, &d.LastHTTPStatus, &d.LastError, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return domain.WebhookDelivery{}, err
	}
	if sessID != nil {
		d.SessionID = *sessID
	}
	if payoutID != nil {
		d.PayoutID = *payoutID
	}
	d.Status = domain.DeliveryStatus(statusRaw)
	return d, nil
}

func scanAttempts(rows pgx.Rows) ([]domain.WebhookAttempt, error) {
	out := make([]domain.WebhookAttempt, 0)
	for rows.Next() {
		var a domain.WebhookAttempt
		var sessID, payoutID *string
		var headersRaw []byte
		if err := rows.Scan(
			&a.ID, &a.DeliveryID, &sessID, &payoutID, &a.EventID, &a.EventType, &a.AttemptNumber,
			&headersRaw, &a.HTTPStatus, &a.ResponseBodySnippet, &a.LatencyMs, &a.ErrorMessage, &a.DeliveredAt,
		); err != nil {
			return nil, err
		}
		if sessID != nil {
			a.SessionID = *sessID
		}
		if payoutID != nil {
			a.PayoutID = *payoutID
		}
		a.RequestHeaders = map[string]string{}
		_ = json.Unmarshal(headersRaw, &a.RequestHeaders)
		out = append(out, a)
	}
	return out, rows.Err()
}

func nullableBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func isUniqueErr(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
