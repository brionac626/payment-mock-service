-- +goose Up
CREATE TABLE IF NOT EXISTS payouts (
    payout_id TEXT PRIMARY KEY,
    merchant_id TEXT NOT NULL REFERENCES merchants(id) ON DELETE RESTRICT,
    provider_profile TEXT NOT NULL DEFAULT 'standard',
    idempotency_key TEXT,
    reference_id TEXT NOT NULL,
    order_number TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('PENDING', 'PROCESSING', 'SUCCEEDED', 'FAILED')),
    amount_minor INTEGER NOT NULL CHECK (amount_minor > 0),
    currency TEXT NOT NULL,
    destination_json TEXT NOT NULL DEFAULT '{}',
    webhook_url TEXT NOT NULL,
    metadata_json TEXT NOT NULL DEFAULT '{}',
    fault_config_json TEXT NOT NULL DEFAULT '{}',
    failure_code TEXT,
    failure_reason TEXT,
    last_event_id TEXT,
    last_event_type TEXT,
    last_event_payload BLOB,
    last_event_content_type TEXT NOT NULL DEFAULT 'application/json',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_payouts_merchant_created ON payouts(merchant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_payouts_reference_id ON payouts(reference_id);
CREATE INDEX IF NOT EXISTS idx_payouts_merchant_status ON payouts(merchant_id, status, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_payouts_merchant_idem
    ON payouts(merchant_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL AND idempotency_key <> '';

-- Rebuild webhook_deliveries and webhook_attempts safely under PRAGMA foreign_keys=ON
-- so session_id becomes nullable and payout_id FK is added without breaking existing rows.
CREATE TABLE webhook_attempts_backup AS
SELECT id, delivery_id, session_id, event_id, event_type, attempt_number,
       request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at
FROM webhook_attempts;

DROP TABLE webhook_attempts;

CREATE TABLE webhook_deliveries_new (
    id TEXT PRIMARY KEY,
    session_id TEXT REFERENCES payment_sessions(session_id) ON DELETE CASCADE,
    payout_id TEXT REFERENCES payouts(payout_id) ON DELETE CASCADE,
    merchant_id TEXT NOT NULL REFERENCES merchants(id) ON DELETE RESTRICT,
    provider_profile TEXT NOT NULL DEFAULT 'standard',
    event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    target_url TEXT NOT NULL,
    content_type TEXT NOT NULL DEFAULT 'application/json',
    payload BLOB NOT NULL,
    corrupt_signature INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL CHECK (status IN ('PENDING', 'DELIVERED', 'DEAD_LETTER')),
    attempts INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 5,
    next_attempt_at TEXT NOT NULL,
    last_http_status INTEGER,
    last_error TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

INSERT INTO webhook_deliveries_new (
    id, session_id, payout_id, merchant_id, provider_profile, event_id, event_type,
    target_url, content_type, payload, corrupt_signature, status, attempts,
    max_attempts, next_attempt_at, last_http_status, last_error, created_at, updated_at
)
SELECT id, session_id, NULL, merchant_id, provider_profile, event_id, event_type,
       target_url, content_type, payload, corrupt_signature, status, attempts,
       max_attempts, next_attempt_at, last_http_status, last_error, created_at, updated_at
FROM webhook_deliveries;

DROP TABLE webhook_deliveries;
ALTER TABLE webhook_deliveries_new RENAME TO webhook_deliveries;

CREATE INDEX idx_webhook_deliveries_due ON webhook_deliveries(status, next_attempt_at);
CREATE INDEX idx_webhook_deliveries_session_id ON webhook_deliveries(session_id, created_at DESC);
CREATE INDEX idx_webhook_deliveries_payout_id ON webhook_deliveries(payout_id, created_at DESC);

CREATE TABLE webhook_attempts (
    id TEXT PRIMARY KEY,
    delivery_id TEXT NOT NULL REFERENCES webhook_deliveries(id) ON DELETE CASCADE,
    session_id TEXT REFERENCES payment_sessions(session_id) ON DELETE CASCADE,
    payout_id TEXT REFERENCES payouts(payout_id) ON DELETE CASCADE,
    event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    attempt_number INTEGER NOT NULL,
    request_headers_json TEXT NOT NULL DEFAULT '{}',
    http_status INTEGER,
    response_body_snippet TEXT,
    latency_ms INTEGER NOT NULL DEFAULT 0,
    error_message TEXT,
    delivered_at TEXT NOT NULL
);

INSERT INTO webhook_attempts (
    id, delivery_id, session_id, payout_id, event_id, event_type, attempt_number,
    request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at
)
SELECT id, delivery_id, session_id, NULL, event_id, event_type, attempt_number,
       request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at
FROM webhook_attempts_backup;

DROP TABLE webhook_attempts_backup;

CREATE INDEX idx_webhook_attempts_session_id ON webhook_attempts(session_id, delivered_at DESC, attempt_number DESC);
CREATE INDEX idx_webhook_attempts_payout_id ON webhook_attempts(payout_id, delivered_at DESC, attempt_number DESC);
CREATE INDEX idx_webhook_attempts_delivery_id ON webhook_attempts(delivery_id, attempt_number DESC);

-- +goose Down
CREATE TABLE webhook_attempts_backup AS
SELECT id, delivery_id, session_id, event_id, event_type, attempt_number,
       request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at
FROM webhook_attempts
WHERE session_id IS NOT NULL;

DROP TABLE webhook_attempts;

CREATE TABLE webhook_deliveries_old (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES payment_sessions(session_id) ON DELETE CASCADE,
    merchant_id TEXT NOT NULL REFERENCES merchants(id) ON DELETE RESTRICT,
    provider_profile TEXT NOT NULL DEFAULT 'standard',
    event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    target_url TEXT NOT NULL,
    content_type TEXT NOT NULL DEFAULT 'application/json',
    payload BLOB NOT NULL,
    corrupt_signature INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL CHECK (status IN ('PENDING', 'DELIVERED', 'DEAD_LETTER')),
    attempts INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 5,
    next_attempt_at TEXT NOT NULL,
    last_http_status INTEGER,
    last_error TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

INSERT INTO webhook_deliveries_old (
    id, session_id, merchant_id, provider_profile, event_id, event_type,
    target_url, content_type, payload, corrupt_signature, status, attempts,
    max_attempts, next_attempt_at, last_http_status, last_error, created_at, updated_at
)
SELECT id, session_id, merchant_id, provider_profile, event_id, event_type,
       target_url, content_type, payload, corrupt_signature, status, attempts,
       max_attempts, next_attempt_at, last_http_status, last_error, created_at, updated_at
FROM webhook_deliveries
WHERE session_id IS NOT NULL;

DROP TABLE webhook_deliveries;
ALTER TABLE webhook_deliveries_old RENAME TO webhook_deliveries;

CREATE INDEX idx_webhook_deliveries_due ON webhook_deliveries(status, next_attempt_at);
CREATE INDEX idx_webhook_deliveries_session_id ON webhook_deliveries(session_id, created_at DESC);

CREATE TABLE webhook_attempts (
    id TEXT PRIMARY KEY,
    delivery_id TEXT NOT NULL REFERENCES webhook_deliveries(id) ON DELETE CASCADE,
    session_id TEXT NOT NULL REFERENCES payment_sessions(session_id) ON DELETE CASCADE,
    event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    attempt_number INTEGER NOT NULL,
    request_headers_json TEXT NOT NULL DEFAULT '{}',
    http_status INTEGER,
    response_body_snippet TEXT,
    latency_ms INTEGER NOT NULL DEFAULT 0,
    error_message TEXT,
    delivered_at TEXT NOT NULL
);

INSERT INTO webhook_attempts (
    id, delivery_id, session_id, event_id, event_type, attempt_number,
    request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at
)
SELECT id, delivery_id, session_id, event_id, event_type, attempt_number,
       request_headers_json, http_status, response_body_snippet, latency_ms, error_message, delivered_at
FROM webhook_attempts_backup;

DROP TABLE webhook_attempts_backup;

CREATE INDEX idx_webhook_attempts_session_id ON webhook_attempts(session_id, delivered_at DESC, attempt_number DESC);
CREATE INDEX idx_webhook_attempts_delivery_id ON webhook_attempts(delivery_id, attempt_number DESC);

DROP TABLE IF EXISTS payouts;
