-- Model per-million-token pricing, tiered & cache/thinking pricing,
-- group coexisting billing modes, cache/cost usage accounting, and prepaid wallets.
--
-- Lossless upgrade: every existing model defaults to pricing_mode = 'legacy'
-- with price_multiplier = 1 and every group defaults to billing_mode =
-- 'quota_then_wallet' with billing_multiplier = 1, so existing deployments
-- preserve identical billing behavior without manual migration.

ALTER TABLE models ADD COLUMN pricing_mode TEXT NOT NULL DEFAULT 'legacy';
ALTER TABLE models ADD COLUMN input_price_per_m DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE models ADD COLUMN output_price_per_m DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE models ADD COLUMN thinking_price_per_m DOUBLE PRECISION NOT NULL DEFAULT -1;
ALTER TABLE models ADD COLUMN cache_read_price_per_m DOUBLE PRECISION NOT NULL DEFAULT -1;
ALTER TABLE models ADD COLUMN cache_write_price_per_m DOUBLE PRECISION NOT NULL DEFAULT -1;
ALTER TABLE models ADD COLUMN cache_write_1h_price_per_m DOUBLE PRECISION NOT NULL DEFAULT -1;
ALTER TABLE models ADD COLUMN request_price DOUBLE PRECISION NOT NULL DEFAULT 0;
ALTER TABLE models ADD COLUMN price_multiplier DOUBLE PRECISION NOT NULL DEFAULT 1;
ALTER TABLE models ADD COLUMN pricing_tier_mode TEXT NOT NULL DEFAULT 'flat';
ALTER TABLE models ADD COLUMN pricing_tiers_json TEXT NOT NULL DEFAULT '';
ALTER TABLE models ADD COLUMN enable_prompt_cache BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE user_groups ADD COLUMN billing_mode TEXT NOT NULL DEFAULT 'quota_then_wallet';
ALTER TABLE user_groups ADD COLUMN billing_multiplier DOUBLE PRECISION NOT NULL DEFAULT 1;

ALTER TABLE usage_records ADD COLUMN cache_read_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_records ADD COLUMN cache_creation_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_records ADD COLUMN cache_creation_5m_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_records ADD COLUMN cache_creation_1h_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_records ADD COLUMN cost_micros BIGINT NOT NULL DEFAULT 0;
ALTER TABLE usage_records ADD COLUMN billing_source TEXT NOT NULL DEFAULT 'quota';

ALTER TABLE usage_rollup_hourly ADD COLUMN cache_read_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE usage_rollup_hourly ADD COLUMN cache_creation_tokens BIGINT NOT NULL DEFAULT 0;
ALTER TABLE usage_rollup_hourly ADD COLUMN cost_micros BIGINT NOT NULL DEFAULT 0;

-- Prepaid wallets stored in exact micro-units (1 unit = 1,000,000 micros)
-- so financial balances never accumulate IEEE-754 floating-point drift.
CREATE TABLE wallets (
    user_id         TEXT PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    balance_micros  BIGINT NOT NULL DEFAULT 0,
    reserved_micros BIGINT NOT NULL DEFAULT 0,
    total_recharged BIGINT NOT NULL DEFAULT 0,
    total_spent     BIGINT NOT NULL DEFAULT 0,
    updated_at      BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE wallet_holds (
    id            TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    model_id      TEXT NOT NULL DEFAULT '',
    amount_micros BIGINT NOT NULL,
    created_at    BIGINT NOT NULL,
    expires_at    BIGINT NOT NULL
);
CREATE INDEX ix_wallet_holds_user ON wallet_holds (user_id);
CREATE INDEX ix_wallet_holds_expires ON wallet_holds (expires_at);

CREATE TABLE wallet_ledger (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    delta_micros    BIGINT NOT NULL,
    balance_after   BIGINT NOT NULL,
    kind            TEXT NOT NULL,
    ref_type        TEXT NOT NULL DEFAULT '',
    ref_id          TEXT NOT NULL DEFAULT '',
    note            TEXT NOT NULL DEFAULT '',
    actor_id        TEXT NOT NULL DEFAULT '',
    idempotency_key TEXT NOT NULL DEFAULT '',
    created_at      BIGINT NOT NULL
);
CREATE INDEX ix_wallet_ledger_user_time ON wallet_ledger (user_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX ux_wallet_ledger_idempotency ON wallet_ledger (idempotency_key) WHERE idempotency_key <> '';
