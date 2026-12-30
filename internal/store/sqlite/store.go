package sqlite

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/brionac626/payment-mock-service/db"
	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/store"
)

// Fixed-width 9-digit nanosecond UTC timestamp ensures lexicographical ordering works in SQLite.
const timeLayout = "2006-01-02T15:04:05.000000000Z"
const deliveryLease = 30 * time.Second

func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

func parseTime(raw string) (time.Time, error) {
	if t, err := time.Parse(timeLayout, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339Nano, raw)
}

// Store implements store.Store backed by pure-Go modernc.org/sqlite.
type Store struct {
	db   *sql.DB
	txMu sync.Mutex
}

// Open opens (and migrates) a SQLite database file, creating parent directories if needed.
func Open(ctx context.Context, path string) (*Store, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("create sqlite dir %s: %w", dir, err)
			}
		}
	}

	sqlDB, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection eliminates SQLITE_BUSY under concurrent goroutines.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
	} {
		if _, err := sqlDB.ExecContext(ctx, pragma); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("exec %s: %w", pragma, err)
		}
	}

	if err := db.MigrateSQLite(ctx, sqlDB); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}

	return &Store{db: sqlDB}, nil
}

func (s *Store) DriverName() string               { return "sqlite" }
func (s *Store) Ping(ctx context.Context) error   { return s.db.PingContext(ctx) }
func (s *Store) Close() error                     { return s.db.Close() }

func (s *Store) WithTx(ctx context.Context, fn func(tx store.Tx) error) error {
	s.txMu.Lock()
	defer s.txMu.Unlock()

	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin sqlite tx: %w", err)
	}
	tx := &sqliteTx{tx: sqlTx}
	if err := fn(tx); err != nil {
		_ = sqlTx.Rollback()
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("commit sqlite tx: %w", err)
	}
	return nil
}

func (s *Store) UpsertMerchant(ctx context.Context, m domain.Merchant) error {
	s.txMu.Lock()
	defer s.txMu.Unlock()

	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	brandingRaw, _ := json.Marshal(m.Branding)
	faultRaw, _ := json.Marshal(m.DefaultFault)
	active := 0
	if m.IsActive {
		active = 1
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO merchants (
			id, display_name, api_key, webhook_secret, default_webhook_url,
			default_return_url, default_currency, provider_profile,
			branding_json, fault_config_json, is_active, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			display_name = excluded.display_name,
			api_key = excluded.api_key,
			webhook_secret = excluded.webhook_secret,
			default_webhook_url = excluded.default_webhook_url,
			default_return_url = excluded.default_return_url,
			default_currency = excluded.default_currency,
			provider_profile = excluded.provider_profile,
			branding_json = excluded.branding_json,
			fault_config_json = excluded.fault_config_json,
			is_active = excluded.is_active,
			updated_at = excluded.updated_at
	`, m.ID, m.DisplayName, m.APIKey, m.WebhookSecret, m.DefaultWebhookURL,
		m.DefaultReturnURL, m.DefaultCurrency, m.ProviderProfile,
		string(brandingRaw), string(faultRaw), active, formatTime(m.CreatedAt), formatTime(m.UpdatedAt))
	if err != nil {
		if isUniqueErr(err) {
			return store.ErrConflict
		}
		return fmt.Errorf("upsert merchant: %w", err)
	}
	return nil
}

func (s *Store) ListMerchants(ctx context.Context) ([]domain.Merchant, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, display_name, api_key, webhook_secret, default_webhook_url,
		       default_return_url, default_currency, provider_profile,
		       branding_json, fault_config_json, is_active, created_at, updated_at
		FROM merchants
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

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
	s.txMu.Lock()
	defer s.txMu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT id, display_name, api_key, webhook_secret, default_webhook_url,
		       default_return_url, default_currency, provider_profile,
		       branding_json, fault_config_json, is_active, created_at, updated_at
		FROM merchants WHERE id = ?
	`, id)
	m, err := scanMerchant(row)
	if errors.Is(err, sql.ErrNoRows) {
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
	s.txMu.Lock()
	defer s.txMu.Unlock()
	row := s.db.QueryRowContext(ctx, sessionSelectCols+` FROM payment_sessions WHERE session_id = ?`, sessionID)
	sess, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return sess, err
}

func (s *Store) ListSessions(ctx context.Context, filter store.SessionFilter) (store.SessionPage, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)

	var where []string
	var args []any
	if filter.MerchantID != "" {
		where = append(where, "merchant_id = ?")
		args = append(args, filter.MerchantID)
	}
	if filter.Status != "" {
		where = append(where, "status = ?")
		args = append(args, filter.Status)
	}
	if q := strings.TrimSpace(filter.OrderQuery); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		where = append(where, "(LOWER(order_id) LIKE ? OR LOWER(order_number) LIKE ? OR LOWER(session_id) LIKE ?)")
		args = append(args, like, like, like)
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM payment_sessions"+whereSQL, args...).Scan(&total); err != nil {
		return store.SessionPage{}, err
	}

	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.db.QueryContext(ctx, sessionSelectCols+" FROM payment_sessions"+whereSQL+" ORDER BY created_at DESC, session_id DESC LIMIT ? OFFSET ?", queryArgs...)
	if err != nil {
		return store.SessionPage{}, err
	}
	defer func() { _ = rows.Close() }()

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
	s.txMu.Lock()
	defer s.txMu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT refund_id, session_id, merchant_id, status, amount_minor, currency, reason, created_at
		FROM refund_records
		WHERE session_id = ?
		ORDER BY created_at DESC, refund_id DESC
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.RefundRecord, 0)
	for rows.Next() {
		var r domain.RefundRecord
		var st, createdRaw string
		if err := rows.Scan(&r.RefundID, &r.SessionID, &r.MerchantID, &st, &r.AmountMinor, &r.Currency, &r.Reason, &createdRaw); err != nil {
			return nil, err
		}
		r.Status = domain.RefundStatus(st)
		r.CreatedAt, _ = parseTime(createdRaw)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) GetPayout(ctx context.Context, payoutID string) (domain.Payout, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	row := s.db.QueryRowContext(ctx, payoutSelectCols+` FROM payouts WHERE payout_id = ?`, payoutID)
	p, err := scanPayout(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Payout{}, store.ErrNotFound
	}
	return p, err
}

func (s *Store) ListPayouts(ctx context.Context, filter store.PayoutFilter) (store.PayoutPage, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)

	var where []string
	var args []any
	if filter.MerchantID != "" {
		where = append(where, "merchant_id = ?")
		args = append(args, filter.MerchantID)
	}
	if filter.Status != "" {
		where = append(where, "status = ?")
		args = append(args, filter.Status)
	}
	if q := strings.TrimSpace(filter.ReferenceQuery); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		where = append(where, "(LOWER(reference_id) LIKE ? OR LOWER(order_number) LIKE ? OR LOWER(payout_id) LIKE ?)")
		args = append(args, like, like, like)
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM payouts"+whereSQL, args...).Scan(&total); err != nil {
		return store.PayoutPage{}, err
	}

	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.db.QueryContext(ctx, payoutSelectCols+" FROM payouts"+whereSQL+" ORDER BY created_at DESC, payout_id DESC LIMIT ? OFFSET ?", queryArgs...)
	if err != nil {
		return store.PayoutPage{}, err
	}
	defer func() { _ = rows.Close() }()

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
	s.txMu.Lock()
	defer s.txMu.Unlock()
	rows, err := s.db.QueryContext(ctx, attemptSelectCols+" FROM webhook_attempts WHERE payout_id = ? ORDER BY delivered_at DESC, attempt_number DESC", payoutID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAttempts(rows)
}

func (s *Store) ListWebhookDeliveries(ctx context.Context, filter store.DeliveryFilter) (store.DeliveryPage, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	page, pageSize := store.NormalizePagination(filter.Page, filter.PageSize)

	var where []string
	var args []any
	if filter.MerchantID != "" {
		where = append(where, "merchant_id = ?")
		args = append(args, filter.MerchantID)
	}
	if filter.SessionID != "" {
		where = append(where, "session_id = ?")
		args = append(args, filter.SessionID)
	}
	if filter.PayoutID != "" {
		where = append(where, "payout_id = ?")
		args = append(args, filter.PayoutID)
	}
	if filter.Status != "" {
		where = append(where, "status = ?")
		args = append(args, filter.Status)
	}
	if filter.EventType != "" {
		where = append(where, "event_type = ?")
		args = append(args, filter.EventType)
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM webhook_deliveries"+whereSQL, args...).Scan(&total); err != nil {
		return store.DeliveryPage{}, err
	}

	queryArgs := append(append([]any{}, args...), pageSize, (page-1)*pageSize)
	rows, err := s.db.QueryContext(ctx, deliverySelectCols+" FROM webhook_deliveries"+whereSQL+" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?", queryArgs...)
	if err != nil {
		return store.DeliveryPage{}, err
	}
	defer func() { _ = rows.Close() }()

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
	s.txMu.Lock()
	defer s.txMu.Unlock()
	row := s.db.QueryRowContext(ctx, deliverySelectCols+" FROM webhook_deliveries WHERE id = ?", deliveryID)
	d, err := scanDelivery(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.WebhookDelivery{}, store.ErrNotFound
	}
	return d, err
}

func (s *Store) ListWebhookAttemptsBySession(ctx context.Context, sessionID string) ([]domain.WebhookAttempt, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	rows, err := s.db.QueryContext(ctx, attemptSelectCols+" FROM webhook_attempts WHERE session_id = ? ORDER BY delivered_at DESC, attempt_number DESC", sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAttempts(rows)
}

func (s *Store) ListWebhookAttemptsByDelivery(ctx context.Context, deliveryID string) ([]domain.WebhookAttempt, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	rows, err := s.db.QueryContext(ctx, attemptSelectCols+" FROM webhook_attempts WHERE delivery_id = ? ORDER BY delivered_at DESC, attempt_number DESC", deliveryID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanAttempts(rows)
}

func (s *Store) GetOverviewStats(ctx context.Context) (store.OverviewStats, error) {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	stats := store.OverviewStats{
		SessionsByStatus: make(map[string]int),
		PayoutsByStatus:  make(map[string]int),
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM merchants").Scan(&stats.TotalMerchants); err != nil {
		return store.OverviewStats{}, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT status, COUNT(*) FROM payment_sessions GROUP BY status")
	if err != nil {
		return store.OverviewStats{}, err
	}
	defer func() { _ = rows.Close() }()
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
	pRows, err := s.db.QueryContext(ctx, "SELECT status, COUNT(*) FROM payouts GROUP BY status")
	if err != nil {
		return store.OverviewStats{}, err
	}
	defer func() { _ = pRows.Close() }()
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
	dRows, err := s.db.QueryContext(ctx, "SELECT status, COUNT(*) FROM webhook_deliveries GROUP BY status")
	if err != nil {
		return store.OverviewStats{}, err
	}
	defer func() { _ = dRows.Close() }()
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

type sqliteTx struct {
	tx *sql.Tx
}

func (t *sqliteTx) GetMerchantByID(ctx context.Context, id string) (domain.Merchant, error) {
	row := t.tx.QueryRowContext(ctx, `
		SELECT id, display_name, api_key, webhook_secret, default_webhook_url,
		       default_return_url, default_currency, provider_profile,
		       branding_json, fault_config_json, is_active, created_at, updated_at
		FROM merchants WHERE id = ?
	`, id)
	m, err := scanMerchant(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Merchant{}, store.ErrNotFound
	}
	return m, err
}

func (t *sqliteTx) GetSessionForUpdate(ctx context.Context, sessionID string) (domain.PaymentSession, error) {
	row := t.tx.QueryRowContext(ctx, sessionSelectCols+" FROM payment_sessions WHERE session_id = ?", sessionID)
	sess, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return sess, err
}

func (t *sqliteTx) GetSessionByIdempotencyKey(ctx context.Context, merchantID, key string) (domain.PaymentSession, error) {
	if key == "" {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	row := t.tx.QueryRowContext(ctx, sessionSelectCols+" FROM payment_sessions WHERE merchant_id = ? AND idempotency_key = ?", merchantID, key)
	sess, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return sess, err
}

func (t *sqliteTx) CreateSession(ctx context.Context, sess domain.PaymentSession) (domain.PaymentSession, error) {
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
	var instrPtr *string
	if sess.PaymentInstruction != nil {
		b, _ := json.Marshal(sess.PaymentInstruction)
		s := string(b)
		instrPtr = &s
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

	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO payment_sessions (
			session_id, merchant_id, provider_profile, idempotency_key, order_id, order_number,
			status, amount_minor, captured_amount_minor, refunded_amount_minor, currency,
			capture_method, payment_method, allowed_payment_methods_json, webhook_url, return_url,
			customer_json, metadata_json, payment_instruction_json, fault_config_json,
			failure_code, failure_reason, last_event_id, last_event_type, last_event_payload,
			last_event_content_type, expires_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, sess.SessionID, sess.MerchantID, sess.ProviderProfile, idemPtr, sess.OrderID, sess.OrderNumber,
		string(sess.Status), sess.AmountMinor, sess.CapturedAmountMinor, sess.RefundedAmountMinor, sess.Currency,
		string(sess.CaptureMethod), string(sess.PaymentMethod), string(allowedRaw), sess.WebhookURL, sess.ReturnURL,
		string(custRaw), string(metaRaw), instrPtr, string(faultRaw),
		sess.FailureCode, sess.FailureReason, sess.LastEventID, sess.LastEventType, sess.LastEventPayload,
		contentType, formatTime(sess.ExpiresAt), formatTime(sess.CreatedAt), formatTime(sess.UpdatedAt))
	if err != nil {
		if isUniqueErr(err) {
			return domain.PaymentSession{}, store.ErrConflict
		}
		return domain.PaymentSession{}, fmt.Errorf("insert session: %w", err)
	}
	return sess, nil
}

func (t *sqliteTx) UpdateSession(ctx context.Context, sess domain.PaymentSession) (domain.PaymentSession, error) {
	sess.UpdatedAt = time.Now().UTC()
	var instrPtr *string
	if sess.PaymentInstruction != nil {
		b, _ := json.Marshal(sess.PaymentInstruction)
		s := string(b)
		instrPtr = &s
	}
	faultRaw, _ := json.Marshal(sess.FaultConfig)
	contentType := sess.LastEventContentType
	if contentType == "" {
		contentType = "application/json"
	}

	res, err := t.tx.ExecContext(ctx, `
		UPDATE payment_sessions SET
			status = ?, captured_amount_minor = ?, refunded_amount_minor = ?,
			payment_method = ?, payment_instruction_json = ?, fault_config_json = ?,
			failure_code = ?, failure_reason = ?, last_event_id = ?, last_event_type = ?,
			last_event_payload = ?, last_event_content_type = ?, updated_at = ?
		WHERE session_id = ?
	`, string(sess.Status), sess.CapturedAmountMinor, sess.RefundedAmountMinor,
		string(sess.PaymentMethod), instrPtr, string(faultRaw),
		sess.FailureCode, sess.FailureReason, sess.LastEventID, sess.LastEventType,
		sess.LastEventPayload, contentType, formatTime(sess.UpdatedAt), sess.SessionID)
	if err != nil {
		return domain.PaymentSession{}, fmt.Errorf("update session: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return domain.PaymentSession{}, store.ErrNotFound
	}
	return sess, nil
}

func (t *sqliteTx) GetPayoutForUpdate(ctx context.Context, payoutID string) (domain.Payout, error) {
	row := t.tx.QueryRowContext(ctx, payoutSelectCols+" FROM payouts WHERE payout_id = ?", payoutID)
	p, err := scanPayout(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Payout{}, store.ErrNotFound
	}
	return p, err
}

func (t *sqliteTx) GetPayoutByIdempotencyKey(ctx context.Context, merchantID, key string) (domain.Payout, error) {
	if key == "" {
		return domain.Payout{}, store.ErrNotFound
	}
	row := t.tx.QueryRowContext(ctx, payoutSelectCols+" FROM payouts WHERE merchant_id = ? AND idempotency_key = ?", merchantID, key)
	p, err := scanPayout(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Payout{}, store.ErrNotFound
	}
	return p, err
}

func (t *sqliteTx) CreatePayout(ctx context.Context, p domain.Payout) (domain.Payout, error) {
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

	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO payouts (
			payout_id, merchant_id, provider_profile, idempotency_key, reference_id, order_number,
			status, amount_minor, currency, destination_json, webhook_url, metadata_json, fault_config_json,
			failure_code, failure_reason, last_event_id, last_event_type, last_event_payload,
			last_event_content_type, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, p.PayoutID, p.MerchantID, p.ProviderProfile, nullableString(p.IdempotencyKey), p.ReferenceID, p.OrderNumber,
		string(p.Status), p.AmountMinor, p.Currency, string(destRaw), p.WebhookURL, string(metaRaw), string(faultRaw),
		p.FailureCode, p.FailureReason, p.LastEventID, p.LastEventType, p.LastEventPayload,
		contentType, formatTime(p.CreatedAt), formatTime(p.UpdatedAt))
	if err != nil {
		if isUniqueErr(err) {
			return domain.Payout{}, store.ErrConflict
		}
		return domain.Payout{}, fmt.Errorf("insert payout: %w", err)
	}
	return p, nil
}

func (t *sqliteTx) UpdatePayout(ctx context.Context, p domain.Payout) (domain.Payout, error) {
	p.UpdatedAt = time.Now().UTC()
	faultRaw, _ := json.Marshal(p.FaultConfig)
	contentType := p.LastEventContentType
	if contentType == "" {
		contentType = "application/json"
	}

	res, err := t.tx.ExecContext(ctx, `
		UPDATE payouts SET
			status = ?, fault_config_json = ?, failure_code = ?, failure_reason = ?,
			last_event_id = ?, last_event_type = ?, last_event_payload = ?,
			last_event_content_type = ?, updated_at = ?
		WHERE payout_id = ?
	`, string(p.Status), string(faultRaw), p.FailureCode, p.FailureReason,
		p.LastEventID, p.LastEventType, p.LastEventPayload,
		contentType, formatTime(p.UpdatedAt), p.PayoutID)
	if err != nil {
		return domain.Payout{}, fmt.Errorf("update payout: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return domain.Payout{}, store.ErrNotFound
	}
	return p, nil
}

func (t *sqliteTx) CreateRefund(ctx context.Context, r domain.RefundRecord) (domain.RefundRecord, error) {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO refund_records (refund_id, session_id, merchant_id, status, amount_minor, currency, reason, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, r.RefundID, r.SessionID, r.MerchantID, string(r.Status), r.AmountMinor, r.Currency, r.Reason, formatTime(r.CreatedAt))
	if err != nil {
		if isUniqueErr(err) {
			return domain.RefundRecord{}, store.ErrConflict
		}
		return domain.RefundRecord{}, err
	}
	return r, nil
}

func (t *sqliteTx) EnqueueWebhookDelivery(ctx context.Context, d domain.WebhookDelivery) (domain.WebhookDelivery, error) {
	now := time.Now().UTC()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	if d.NextAttemptAt.IsZero() {
		d.NextAttemptAt = now
	}
	d.UpdatedAt = now
	corrupt := 0
	if d.CorruptSignature {
		corrupt = 1
	}
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO webhook_deliveries (
			id, session_id, payout_id, merchant_id, provider_profile, event_id, event_type,
			target_url, content_type, payload, corrupt_signature, status, attempts,
			max_attempts, next_attempt_at, last_http_status, last_error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, d.ID, nullableString(d.SessionID), nullableString(d.PayoutID), d.MerchantID, d.ProviderProfile, d.EventID, d.EventType,
		d.TargetURL, d.ContentType, d.Payload, corrupt, string(d.Status), d.Attempts,
		d.MaxAttempts, formatTime(d.NextAttemptAt), d.LastHTTPStatus, d.LastError,
		formatTime(d.CreatedAt), formatTime(d.UpdatedAt))
	if err != nil {
		if isUniqueErr(err) {
			return domain.WebhookDelivery{}, store.ErrConflict
		}
		return domain.WebhookDelivery{}, err
	}
	return d, nil
}

func (t *sqliteTx) ClaimDueDeliveries(ctx context.Context, now time.Time, limit int) ([]domain.WebhookDelivery, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := t.tx.QueryContext(ctx, deliverySelectCols+`
		FROM webhook_deliveries
		WHERE status = ? AND next_attempt_at <= ?
		ORDER BY next_attempt_at ASC, id ASC
		LIMIT ?
	`, string(domain.DeliveryPending), formatTime(now), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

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

	leaseUntil := formatTime(now.Add(deliveryLease))
	updatedAt := formatTime(now)
	for _, d := range out {
		if _, err := t.tx.ExecContext(ctx, `
			UPDATE webhook_deliveries SET next_attempt_at = ?, updated_at = ? WHERE id = ?
		`, leaseUntil, updatedAt, d.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (t *sqliteTx) UpdateDeliveryResult(ctx context.Context, d domain.WebhookDelivery) error {
	d.UpdatedAt = time.Now().UTC()
	res, err := t.tx.ExecContext(ctx, `
		UPDATE webhook_deliveries SET
			status = ?, attempts = ?, next_attempt_at = ?, last_http_status = ?, last_error = ?, updated_at = ?
		WHERE id = ?
	`, string(d.Status), d.Attempts, formatTime(d.NextAttemptAt), d.LastHTTPStatus, d.LastError, formatTime(d.UpdatedAt), d.ID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t *sqliteTx) InsertWebhookAttempt(ctx context.Context, a domain.WebhookAttempt) error {
	if a.DeliveredAt.IsZero() {
		a.DeliveredAt = time.Now().UTC()
	}
	headers := a.RequestHeaders
	if headers == nil {
		headers = map[string]string{}
	}
	headersRaw, _ := json.Marshal(headers)
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO webhook_attempts (
			id, delivery_id, session_id, payout_id, event_id, event_type, attempt_number,
			request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, a.ID, a.DeliveryID, nullableString(a.SessionID), nullableString(a.PayoutID), a.EventID, a.EventType, a.AttemptNumber,
		string(headersRaw), a.HTTPStatus, a.ResponseBodySnippet, a.LatencyMs, a.ErrorMessage, formatTime(a.DeliveredAt))
	return err
}

func (t *sqliteTx) ListExpiredSessionsForUpdate(ctx context.Context, now time.Time, limit int) ([]domain.PaymentSession, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := t.tx.QueryContext(ctx, sessionSelectCols+`
		FROM payment_sessions
		WHERE status IN (?, ?) AND expires_at <= ?
		ORDER BY expires_at ASC
		LIMIT ?
	`, string(domain.StatusPending), string(domain.StatusAwaitingAction), formatTime(now), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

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
	status, amount_minor, captured_amount_minor, refunded_amount_minor, currency,
	capture_method, payment_method, allowed_payment_methods_json, webhook_url, return_url,
	customer_json, metadata_json, payment_instruction_json, fault_config_json,
	failure_code, failure_reason, last_event_id, last_event_type, last_event_payload,
	last_event_content_type, expires_at, created_at, updated_at`

const payoutSelectCols = `SELECT payout_id, merchant_id, provider_profile, COALESCE(idempotency_key, ''), reference_id, order_number,
	status, amount_minor, currency, destination_json, webhook_url, metadata_json, fault_config_json,
	failure_code, failure_reason, last_event_id, last_event_type, last_event_payload,
	last_event_content_type, created_at, updated_at`

const deliverySelectCols = `SELECT id, session_id, payout_id, merchant_id, provider_profile, event_id, event_type,
	target_url, content_type, payload, corrupt_signature, status, attempts,
	max_attempts, next_attempt_at, last_http_status, last_error, created_at, updated_at`

const attemptSelectCols = `SELECT id, delivery_id, session_id, payout_id, event_id, event_type, attempt_number,
	request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at`

func scanMerchant(sc scanner) (domain.Merchant, error) {
	var m domain.Merchant
	var brandingRaw, faultRaw, createdRaw, updatedRaw string
	var active int
	if err := sc.Scan(
		&m.ID, &m.DisplayName, &m.APIKey, &m.WebhookSecret, &m.DefaultWebhookURL,
		&m.DefaultReturnURL, &m.DefaultCurrency, &m.ProviderProfile,
		&brandingRaw, &faultRaw, &active, &createdRaw, &updatedRaw,
	); err != nil {
		return domain.Merchant{}, err
	}
	_ = json.Unmarshal([]byte(brandingRaw), &m.Branding)
	_ = json.Unmarshal([]byte(faultRaw), &m.DefaultFault)
	m.IsActive = active == 1
	m.CreatedAt, _ = parseTime(createdRaw)
	m.UpdatedAt, _ = parseTime(updatedRaw)
	return m, nil
}

func scanSession(sc scanner) (domain.PaymentSession, error) {
	var s domain.PaymentSession
	var statusRaw, captureRaw, methodRaw string
	var allowedRaw, custRaw, metaRaw, faultRaw string
	var instrPtr sql.NullString
	var failCode, failReason, lastEvtID, lastEvtType sql.NullString
	var expiresRaw, createdRaw, updatedRaw string

	if err := sc.Scan(
		&s.SessionID, &s.MerchantID, &s.ProviderProfile, &s.IdempotencyKey, &s.OrderID, &s.OrderNumber,
		&statusRaw, &s.AmountMinor, &s.CapturedAmountMinor, &s.RefundedAmountMinor, &s.Currency,
		&captureRaw, &methodRaw, &allowedRaw, &s.WebhookURL, &s.ReturnURL,
		&custRaw, &metaRaw, &instrPtr, &faultRaw,
		&failCode, &failReason, &lastEvtID, &lastEvtType, &s.LastEventPayload,
		&s.LastEventContentType, &expiresRaw, &createdRaw, &updatedRaw,
	); err != nil {
		return domain.PaymentSession{}, err
	}
	s.Status = domain.SessionStatus(statusRaw)
	s.CaptureMethod = domain.CaptureMethod(captureRaw)
	s.PaymentMethod = domain.PaymentMethod(methodRaw)
	_ = json.Unmarshal([]byte(allowedRaw), &s.AllowedPaymentMethods)
	_ = json.Unmarshal([]byte(custRaw), &s.Customer)
	s.Metadata = map[string]string{}
	_ = json.Unmarshal([]byte(metaRaw), &s.Metadata)
	if instrPtr.Valid && instrPtr.String != "" {
		var pi domain.PaymentInstruction
		if json.Unmarshal([]byte(instrPtr.String), &pi) == nil {
			s.PaymentInstruction = &pi
		}
	}
	_ = json.Unmarshal([]byte(faultRaw), &s.FaultConfig)
	if failCode.Valid {
		v := failCode.String
		s.FailureCode = &v
	}
	if failReason.Valid {
		v := failReason.String
		s.FailureReason = &v
	}
	if lastEvtID.Valid {
		v := lastEvtID.String
		s.LastEventID = &v
	}
	if lastEvtType.Valid {
		v := lastEvtType.String
		s.LastEventType = &v
	}
	s.ExpiresAt, _ = parseTime(expiresRaw)
	s.CreatedAt, _ = parseTime(createdRaw)
	s.UpdatedAt, _ = parseTime(updatedRaw)
	return s, nil
}

func scanPayout(sc scanner) (domain.Payout, error) {
	var p domain.Payout
	var statusRaw, destRaw, metaRaw, faultRaw string
	var failCode, failReason, lastEvtID, lastEvtType sql.NullString
	var createdRaw, updatedRaw string

	if err := sc.Scan(
		&p.PayoutID, &p.MerchantID, &p.ProviderProfile, &p.IdempotencyKey, &p.ReferenceID, &p.OrderNumber,
		&statusRaw, &p.AmountMinor, &p.Currency, &destRaw, &p.WebhookURL, &metaRaw, &faultRaw,
		&failCode, &failReason, &lastEvtID, &lastEvtType, &p.LastEventPayload,
		&p.LastEventContentType, &createdRaw, &updatedRaw,
	); err != nil {
		return domain.Payout{}, err
	}
	p.Status = domain.PayoutStatus(statusRaw)
	_ = json.Unmarshal([]byte(destRaw), &p.Destination)
	p.Metadata = map[string]string{}
	_ = json.Unmarshal([]byte(metaRaw), &p.Metadata)
	_ = json.Unmarshal([]byte(faultRaw), &p.FaultConfig)
	if failCode.Valid {
		v := failCode.String
		p.FailureCode = &v
	}
	if failReason.Valid {
		v := failReason.String
		p.FailureReason = &v
	}
	if lastEvtID.Valid {
		v := lastEvtID.String
		p.LastEventID = &v
	}
	if lastEvtType.Valid {
		v := lastEvtType.String
		p.LastEventType = &v
	}
	p.CreatedAt, _ = parseTime(createdRaw)
	p.UpdatedAt, _ = parseTime(updatedRaw)
	return p, nil
}

func scanDelivery(sc scanner) (domain.WebhookDelivery, error) {
	var d domain.WebhookDelivery
	var corrupt int
	var sessID, payoutID sql.NullString
	var statusRaw, nextRaw, createdRaw, updatedRaw string
	var lastStatus sql.NullInt64
	var lastErr sql.NullString
	if err := sc.Scan(
		&d.ID, &sessID, &payoutID, &d.MerchantID, &d.ProviderProfile, &d.EventID, &d.EventType,
		&d.TargetURL, &d.ContentType, &d.Payload, &corrupt, &statusRaw, &d.Attempts,
		&d.MaxAttempts, &nextRaw, &lastStatus, &lastErr, &createdRaw, &updatedRaw,
	); err != nil {
		return domain.WebhookDelivery{}, err
	}
	if sessID.Valid {
		d.SessionID = sessID.String
	}
	if payoutID.Valid {
		d.PayoutID = payoutID.String
	}
	d.CorruptSignature = corrupt == 1
	d.Status = domain.DeliveryStatus(statusRaw)
	d.NextAttemptAt, _ = parseTime(nextRaw)
	d.CreatedAt, _ = parseTime(createdRaw)
	d.UpdatedAt, _ = parseTime(updatedRaw)
	if lastStatus.Valid {
		v := int32(lastStatus.Int64)
		d.LastHTTPStatus = &v
	}
	if lastErr.Valid {
		v := lastErr.String
		d.LastError = &v
	}
	return d, nil
}

func scanAttempts(rows *sql.Rows) ([]domain.WebhookAttempt, error) {
	out := make([]domain.WebhookAttempt, 0)
	for rows.Next() {
		var a domain.WebhookAttempt
		var sessID, payoutID sql.NullString
		var headersRaw, deliveredRaw string
		var httpStatus sql.NullInt64
		var snippet, errMsg sql.NullString
		if err := rows.Scan(
			&a.ID, &a.DeliveryID, &sessID, &payoutID, &a.EventID, &a.EventType, &a.AttemptNumber,
			&headersRaw, &httpStatus, &snippet, &a.LatencyMs, &errMsg, &deliveredRaw,
		); err != nil {
			return nil, err
		}
		if sessID.Valid {
			a.SessionID = sessID.String
		}
		if payoutID.Valid {
			a.PayoutID = payoutID.String
		}
		a.RequestHeaders = map[string]string{}
		_ = json.Unmarshal([]byte(headersRaw), &a.RequestHeaders)
		if httpStatus.Valid {
			v := int32(httpStatus.Int64)
			a.HTTPStatus = &v
		}
		if snippet.Valid {
			v := snippet.String
			a.ResponseBodySnippet = &v
		}
		if errMsg.Valid {
			v := errMsg.String
			a.ErrorMessage = &v
		}
		a.DeliveredAt, _ = parseTime(deliveredRaw)
		out = append(out, a)
	}
	return out, rows.Err()
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "PRIMARY KEY constraint failed")
}
