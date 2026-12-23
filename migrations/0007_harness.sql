-- ULT-34: the harness that produced a row and the model backend that served
-- it. Rows from before this migration are Claude Code; backend is a label
-- (never a URL) and NULL when unknown.
ALTER TABLE session
    ADD COLUMN IF NOT EXISTS harness TEXT NOT NULL DEFAULT 'claude-code',
    ADD COLUMN IF NOT EXISTS backend TEXT;
ALTER TABLE agent_run
    ADD COLUMN IF NOT EXISTS harness TEXT NOT NULL DEFAULT 'claude-code',
    ADD COLUMN IF NOT EXISTS backend TEXT;
ALTER TABLE api_usage
    ADD COLUMN IF NOT EXISTS harness TEXT NOT NULL DEFAULT 'claude-code',
    ADD COLUMN IF NOT EXISTS backend TEXT;

-- The closed set of domain.Harnesses.
ALTER TABLE session DROP CONSTRAINT IF EXISTS session_harness_check;
ALTER TABLE session ADD CONSTRAINT session_harness_check CHECK (harness IN ('claude-code', 'codex'));
ALTER TABLE agent_run DROP CONSTRAINT IF EXISTS agent_run_harness_check;
ALTER TABLE agent_run ADD CONSTRAINT agent_run_harness_check CHECK (harness IN ('claude-code', 'codex'));
ALTER TABLE api_usage DROP CONSTRAINT IF EXISTS api_usage_harness_check;
ALTER TABLE api_usage ADD CONSTRAINT api_usage_harness_check CHECK (harness IN ('claude-code', 'codex'));
