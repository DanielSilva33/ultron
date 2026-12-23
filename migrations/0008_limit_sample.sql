-- ULT-09b: plan-limit samples read from a status-line file by the edge. One
-- row per (meter, window, sample time): a shipper retry inserts nothing. No
-- host column: a meter is per account, not per machine.
CREATE TABLE IF NOT EXISTS limit_sample (
    meter          TEXT NOT NULL CHECK (meter IN ('anthropic-plan', 'openai-plan')),
    window_minutes INTEGER NOT NULL CHECK (window_minutes BETWEEN 1 AND 44640),
    utilization    DOUBLE PRECISION NOT NULL CHECK (utilization >= 0 AND utilization < 'Infinity'),
    resets_at      TIMESTAMPTZ,
    sampled_at     TIMESTAMPTZ NOT NULL,
    ingested_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- Uniqueness and the latest-per-window read share one index.
CREATE UNIQUE INDEX IF NOT EXISTS limit_sample_latest_idx
    ON limit_sample (meter, window_minutes, sampled_at DESC);

GRANT SELECT, INSERT ON limit_sample TO ultron_app;
GRANT SELECT ON limit_sample TO ultron_ro;
