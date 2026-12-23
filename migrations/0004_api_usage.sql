-- Per-API-call token usage read from transcripts by the edge (ULT-05). One row
-- per message id: a resumed session copies earlier calls into a new file, and
-- the dedup keeps them from counting twice. No FK on session: usage from
-- sessions that predate the hook has no session row.
CREATE TABLE IF NOT EXISTS api_usage (
    message_id             TEXT PRIMARY KEY,
    host_id                TEXT NOT NULL REFERENCES host (id),
    session_id             TEXT NOT NULL,
    agent_id               TEXT,
    model                  TEXT NOT NULL,
    ts                     TIMESTAMPTZ NOT NULL,
    input_tokens           BIGINT NOT NULL CHECK (input_tokens >= 0),
    output_tokens          BIGINT NOT NULL CHECK (output_tokens >= 0),
    cache_creation_tokens  BIGINT NOT NULL CHECK (cache_creation_tokens >= 0),
    cache_read_tokens      BIGINT NOT NULL CHECK (cache_read_tokens >= 0),
    ingested_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS api_usage_session_idx ON api_usage (session_id, ts);
CREATE INDEX IF NOT EXISTS api_usage_ts_idx ON api_usage (ts);

GRANT SELECT, INSERT, UPDATE ON api_usage TO ultron_app;
GRANT SELECT ON api_usage TO ultron_ro;
