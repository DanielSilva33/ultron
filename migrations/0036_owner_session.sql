-- ULTRON-54: the owner's browser. `ultron board open` files the hash of a
-- code, good once and for 5 minutes; the page trades it for a token, kept
-- here as a hash too. Neither table holds anything that opens the brain.
-- item_event_told_idx finds what the owner answered or sent since a time.
-- New tables and one index only, so the image before this one runs on.
-- additive: yes
-- Reversal: DROP TABLE owner_session, owner_code; DROP INDEX
-- item_event_told_idx; then DELETE FROM schema_migrations WHERE version = 36,
-- or a later deploy skips this file. Every browser asks for a new code then.
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS owner_code (
    hash       TEXT PRIMARY KEY CHECK (hash ~ '^[0-9a-f]{64}$'),
    made_at    TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ
);
CREATE TABLE IF NOT EXISTS owner_session (
    hash       TEXT PRIMARY KEY CHECK (hash ~ '^[0-9a-f]{64}$'),
    made_at    TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    last_seen  TIMESTAMPTZ NOT NULL,
    ended_at   TIMESTAMPTZ
);
GRANT SELECT, INSERT ON owner_code, owner_session TO ultron_app;
GRANT UPDATE (used_at) ON owner_code TO ultron_app;
GRANT UPDATE (last_seen, ended_at) ON owner_session TO ultron_app;
CREATE INDEX IF NOT EXISTS item_event_told_idx ON item_event (at)
    WHERE by = 'operator' AND op IN ('unblock', 'add');
