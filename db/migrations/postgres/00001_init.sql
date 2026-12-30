-- +goose Up
CREATE TABLE merchants (
    id TEXT PRIMARY KEY,
    display_name TEXT NOT NULL,
    api_key TEXT NOT NULL UNIQUE,
    webhook_secret TEXT NOT NULL,
    default_webhook_url TEXT NOT NULL DEFAULT '',
    default_return_url TEXT NOT NULL DEFAULT '',
    default_currency TEXT NOT NULL DEFAULT 'TWD',
    provider_profile TEXT NOT NULL DEFAULT 'standard',
    branding_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    fault_config_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    is_active BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE payment_sessions (
    session_id TEXT PRIMARY KEY,
    merchant_id TEXT NOT NULL REFERENCES merchants(id) ON DELETE RESTRICT,
    provider_profile TEXT NOT NULL DEFAULT 'standard',
    idempotency_key TEXT,
    order_id TEXT NOT NULL,
    order_number TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN (
        'PENDING',
        'AWAITING_ACTION',
        'AUTHORIZED',
        'SUCCEEDED',
        'PARTIALLY_REFUNDED',
        'REFUNDED',
        'FAILED',
        'EXPIRED',
        'VOIDED'
    )),
    amount_minor BIGINT NOT NULL CHECK (amount_minor >= 0),
    captured_amount_minor BIGINT NOT NULL DEFAULT 0 CHECK (captured_amount_minor >= 0),
    refunded_amount_minor BIGINT NOT NULL DEFAULT 0 CHECK (refunded_amount_minor >= 0),
    currency CHAR(3) NOT NULL,
    capture_method TEXT NOT NULL DEFAULT 'automatic' CHECK (capture_method IN ('automatic', 'manual')),
    payment_method TEXT NOT NULL DEFAULT '',
    allowed_payment_methods_json JSONB NOT NULL DEFAULT '["card","atm","cvs","wallet"]'::jsonb,
    webhook_url TEXT NOT NULL,
    return_url TEXT NOT NULL,
    customer_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    payment_instruction_json JSONB,
    fault_config_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    failure_code TEXT,
    failure_reason TEXT,
    last_event_id TEXT,
    last_event_type TEXT,
    last_event_payload BYTEA,
    last_event_content_type TEXT NOT NULL DEFAULT 'application/json',
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_payment_sessions_merchant_created ON payment_sessions(merchant_id, created_at DESC);
CREATE INDEX idx_payment_sessions_order_id ON payment_sessions(order_id);
CREATE INDEX idx_payment_sessions_status_expires ON payment_sessions(status, expires_at);
CREATE UNIQUE INDEX idx_payment_sessions_merchant_idem
    ON payment_sessions(merchant_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL AND idempotency_key <> '';

CREATE TABLE refund_records (
    refund_id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES payment_sessions(session_id) ON DELETE CASCADE,
    merchant_id TEXT NOT NULL REFERENCES merchants(id) ON DELETE RESTRICT,
    status TEXT NOT NULL CHECK (status IN ('PENDING', 'SUCCEEDED', 'FAILED')),
    amount_minor BIGINT NOT NULL CHECK (amount_minor > 0),
    currency CHAR(3) NOT NULL,
    reason TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_refund_records_session_id ON refund_records(session_id, created_at DESC);

CREATE TABLE webhook_deliveries (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES payment_sessions(session_id) ON DELETE CASCADE,
    merchant_id TEXT NOT NULL REFERENCES merchants(id) ON DELETE RESTRICT,
    provider_profile TEXT NOT NULL DEFAULT 'standard',
    event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    target_url TEXT NOT NULL,
    content_type TEXT NOT NULL DEFAULT 'application/json',
    payload BYTEA NOT NULL,
    corrupt_signature BOOLEAN NOT NULL DEFAULT false,
    status TEXT NOT NULL CHECK (status IN ('PENDING', 'DELIVERED', 'DEAD_LETTER')),
    attempts INT NOT NULL DEFAULT 0,
    max_attempts INT NOT NULL DEFAULT 5,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_http_status INT,
    last_error TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_webhook_deliveries_due ON webhook_deliveries(status, next_attempt_at);
CREATE INDEX idx_webhook_deliveries_session_id ON webhook_deliveries(session_id, created_at DESC);

CREATE TABLE webhook_attempts (
    id TEXT PRIMARY KEY,
    delivery_id TEXT NOT NULL REFERENCES webhook_deliveries(id) ON DELETE CASCADE,
    session_id TEXT NOT NULL REFERENCES payment_sessions(session_id) ON DELETE CASCADE,
    event_id TEXT NOT NULL,
    event_type TEXT NOT NULL,
    attempt_number INT NOT NULL,
    request_headers_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    http_status INT,
    response_body_snippet TEXT,
    latency_ms BIGINT NOT NULL DEFAULT 0,
    error_message TEXT,
    delivered_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_webhook_attempts_session_id ON webhook_attempts(session_id, delivered_at DESC, attempt_number DESC);
CREATE INDEX idx_webhook_attempts_delivery_id ON webhook_attempts(delivery_id, attempt_number DESC);

-- +goose Down
DROP TABLE IF EXISTS webhook_attempts;
DROP TABLE IF EXISTS webhook_deliveries;
DROP TABLE IF EXISTS refund_records;
DROP TABLE IF EXISTS payment_sessions;
DROP TABLE IF EXISTS merchants;
