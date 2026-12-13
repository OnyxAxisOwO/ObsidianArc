-- Commercialization plugin schema: plans, orders, coupons, and affiliate commissions.

CREATE TABLE IF NOT EXISTS commerce_plans (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    description   TEXT NOT NULL DEFAULT '',
    kind          TEXT NOT NULL DEFAULT 'topup',
    price_cents   BIGINT NOT NULL DEFAULT 0,
    wallet_micros BIGINT NOT NULL DEFAULT 0,
    group_id      TEXT NOT NULL DEFAULT '',
    group_days    INTEGER NOT NULL DEFAULT 0,
    enabled       BOOLEAN NOT NULL DEFAULT TRUE,
    sort_order    INTEGER NOT NULL DEFAULT 0,
    created_at    BIGINT NOT NULL,
    updated_at    BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS commerce_orders (
    id            TEXT PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    plan_id       TEXT NOT NULL DEFAULT '',
    plan_name     TEXT NOT NULL DEFAULT '',
    gateway       TEXT NOT NULL DEFAULT 'manual',
    external_id   TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'pending',
    amount_cents  BIGINT NOT NULL DEFAULT 0,
    currency      TEXT NOT NULL DEFAULT 'USD',
    wallet_micros BIGINT NOT NULL DEFAULT 0,
    group_id      TEXT NOT NULL DEFAULT '',
    group_days    INTEGER NOT NULL DEFAULT 0,
    coupon_code   TEXT NOT NULL DEFAULT '',
    checkout_url  TEXT NOT NULL DEFAULT '',
    note          TEXT NOT NULL DEFAULT '',
    paid_at       BIGINT NOT NULL DEFAULT 0,
    refunded_at   BIGINT NOT NULL DEFAULT 0,
    created_at    BIGINT NOT NULL,
    updated_at    BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_commerce_orders_user ON commerce_orders(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_commerce_orders_status ON commerce_orders(status, created_at DESC);

CREATE TABLE IF NOT EXISTS commerce_coupons (
    id            TEXT PRIMARY KEY,
    code          TEXT NOT NULL UNIQUE,
    kind          TEXT NOT NULL DEFAULT 'wallet_credit',
    wallet_micros BIGINT NOT NULL DEFAULT 0,
    group_id      TEXT NOT NULL DEFAULT '',
    group_days    INTEGER NOT NULL DEFAULT 0,
    max_uses      INTEGER NOT NULL DEFAULT 1,
    used_count    INTEGER NOT NULL DEFAULT 0,
    expires_at    BIGINT NOT NULL DEFAULT 0,
    enabled       BOOLEAN NOT NULL DEFAULT TRUE,
    note          TEXT NOT NULL DEFAULT '',
    created_at    BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS commerce_coupon_redemptions (
    id         TEXT PRIMARY KEY,
    coupon_id  TEXT NOT NULL REFERENCES commerce_coupons(id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at BIGINT NOT NULL,
    UNIQUE (coupon_id, user_id)
);

CREATE TABLE IF NOT EXISTS commerce_commissions (
    id                TEXT PRIMARY KEY,
    order_id          TEXT NOT NULL UNIQUE REFERENCES commerce_orders(id) ON DELETE CASCADE,
    inviter_id        TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    invitee_id        TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    commission_micros BIGINT NOT NULL DEFAULT 0,
    rate_pct          DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_at        BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_commerce_commissions_inviter ON commerce_commissions(inviter_id, created_at DESC);
