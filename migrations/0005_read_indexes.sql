-- Indexes for the read API (ULT-10). Every read route runs as ultron_ro; the
-- grants below restate what it reads, so the read path does not depend on a
-- grant made in passing by an older migration.
CREATE INDEX IF NOT EXISTS agent_run_started_idx ON agent_run (started_at, id);
CREATE INDEX IF NOT EXISTS agent_run_project_started_idx ON agent_run (project_slug, started_at, id);
CREATE INDEX IF NOT EXISTS agent_run_open_idx ON agent_run (last_seen) WHERE ended_at IS NULL;
CREATE INDEX IF NOT EXISTS session_project_seen_idx ON session (project_slug, last_seen);
CREATE INDEX IF NOT EXISTS session_item_seen_idx ON session (last_seen) WHERE item IS NOT NULL;
CREATE INDEX IF NOT EXISTS run_event_tool_idx ON run_event (project_slug, ts)
    WHERE type IN ('tool_post', 'tool_fail', 'commit');
CREATE INDEX IF NOT EXISTS api_usage_agent_idx ON api_usage (agent_id) WHERE agent_id IS NOT NULL;

GRANT SELECT ON host, project, session, agent_run, run_event, api_usage TO ultron_ro;
