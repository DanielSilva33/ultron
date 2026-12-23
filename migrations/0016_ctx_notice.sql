-- TE-03a: main-session context gauge. ctx_gauge holds one armed flag per
-- session (no row: armed); ctx_notice holds one row per upward crossing,
-- keyed by the call that crossed, so a replay raises nothing. No FK on
-- session, as on api_usage.
CREATE TABLE IF NOT EXISTS ctx_gauge (
    session_id  TEXT PRIMARY KEY,
    armed       BOOLEAN NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS ctx_notice (
    message_id  TEXT PRIMARY KEY REFERENCES api_usage (message_id),
    session_id  TEXT NOT NULL,
    ts          TIMESTAMPTZ NOT NULL,
    ctx_tokens  BIGINT NOT NULL CHECK (ctx_tokens >= 0),
    threshold   BIGINT NOT NULL CHECK (threshold > 0)
);
CREATE INDEX IF NOT EXISTS ctx_notice_session_idx ON ctx_notice (session_id, ts);

GRANT SELECT, INSERT, UPDATE ON ctx_gauge TO ultron_app;
GRANT SELECT, INSERT ON ctx_notice TO ultron_app;
GRANT SELECT ON ctx_gauge, ctx_notice TO ultron_ro;
