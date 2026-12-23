-- ULT-12a fix 1: a run's own cwd, so `ultron card` resolves a subagent's
-- worktree (a subagent never moves its session's cwd). Like session.cwd it
-- is relative to the project folder, follows the earliest (ts, event_id)
-- key, and stays NULL under the telemetry tier. Existing rows stay NULL.
ALTER TABLE agent_run
    ADD COLUMN IF NOT EXISTS cwd     TEXT,
    ADD COLUMN IF NOT EXISTS cwd_key TEXT COLLATE "C";
