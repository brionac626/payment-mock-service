-- +goose Up
CREATE TABLE IF NOT EXISTS payouts (
    payout_id TEXT PRIMARY KEY,
    merchant_id TEXT NOT NULL REFERENCES merchants(id) ON DELETE RESTRICT,
    provider_profile TEXT NOT NULL DEFAULT 'standard',
    idempotency_key TEXT,
    reference_id TEXT NOT NULL,
    order_number TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('PENDING', 'PROCESSING', 'SUCCEEDED', 'FAILED')),
    amount_minor BIGINT NOT NULL CHECK (amount_minor > 0),
    currency CHAR(3) NOT NULL,
    destination_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    webhook_url TEXT NOT NULL,
    metadata_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    fault_config_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    failure_code TEXT,
    failure_reason TEXT,
    last_event_id TEXT,
    last_event_type TEXT,
    last_event_payload BYTEA,
    last_event_content_type TEXT NOT NULL DEFAULT 'application/json',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_payouts_merchant_created ON payouts(merchant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_payouts_reference_id ON payouts(reference_id);
CREATE INDEX IF NOT EXISTS idx_payouts_merchant_status ON payouts(merchant_id, status, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_payouts_merchant_idem
    ON payouts(merchant_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL AND idempotency_key <> '';

ALTER TABLE webhook_deliveries ALTER COLUMN session_id DROP NOT NULL;
ALTER TABLE webhook_deliveries ADD COLUMN IF NOT EXISTS payout_id TEXT REFERENCES payouts(payout_id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_payout_id ON webhook_deliveries(payout_id, created_at DESC);

ALTER TABLE webhook_attempts ALTER COLUMN session_id DROP NOT NULL;
ALTER TABLE webhook_attempts ADD COLUMN IF NOT EXISTS payout_id TEXT REFERENCES payouts(payout_id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_webhook_attempts_payout_id ON webhook_attempts(payout_id, delivered_at DESC, attempt_number DESC);

-- +goose Down
DELETE FROM webhook_attempts WHERE session_id IS NULL;
DELETE FROM webhook_deliveries WHERE session_id IS NULL;

DROP INDEX IF EXISTS idx_webhook_attempts_payout_id;
ALTER TABLE webhook_attempts DROP COLUMN IF EXISTS payout_id;
ALTER TABLE webhook_attempts ALTER COLUMN session_id SET NOT NULL;

DROP INDEX IF EXISTS idx_webhook_deliveries_payout_id;
ALTER TABLE webhook_deliveries DROP COLUMN IF EXISTS payout_id;
ALTER TABLE webhook_deliveries ALTER COLUMN session_id SET NOT NULL;

DROP TABLE IF EXISTS payouts;
