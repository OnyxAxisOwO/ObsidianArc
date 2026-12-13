-- Content moderation plugin schema: audit log of flagged and blocked turns.

CREATE TABLE IF NOT EXISTS moderation_events (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    username   TEXT NOT NULL DEFAULT '',
    source     TEXT NOT NULL DEFAULT 'web',
    stage      TEXT NOT NULL DEFAULT 'prompt',
    action     TEXT NOT NULL DEFAULT 'block',
    rule       TEXT NOT NULL DEFAULT '',
    snippet    TEXT NOT NULL DEFAULT '',
    model_id   TEXT NOT NULL DEFAULT '',
    created_at BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_moderation_events_user ON moderation_events(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_moderation_events_created ON moderation_events(created_at DESC);
