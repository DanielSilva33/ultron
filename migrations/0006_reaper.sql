-- ULT-09a: the reaper marks a run 'killed' when it stops moving without a stop
-- event (SIGKILL sends none) or when its session ended.
ALTER TABLE agent_run DROP CONSTRAINT IF EXISTS agent_run_status_check;
ALTER TABLE agent_run ADD CONSTRAINT agent_run_status_check
    CHECK (status IN ('running', 'idle', 'done', 'limit_hit', 'failed', 'killed'));

-- The reaper scans running runs only.
CREATE INDEX IF NOT EXISTS agent_run_running_idx ON agent_run (last_seen) WHERE status = 'running';

-- Run model and effort keyed on (ts, event_id), as session's in 0003: the
-- latest event that carries the attribute wins, whatever the arrival order.
ALTER TABLE agent_run
    ADD COLUMN IF NOT EXISTS model_key  TEXT COLLATE "C",
    ADD COLUMN IF NOT EXISTS effort_key TEXT COLLATE "C";

UPDATE agent_run SET
    model_key  = CASE WHEN model  IS NOT NULL THEN '' END,
    effort_key = CASE WHEN effort IS NOT NULL THEN '' END
WHERE model_key IS NULL AND effort_key IS NULL;
