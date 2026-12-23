-- ULT-12d: the tier-downgrade purge nulls a project's standard-only
-- run_event text. No index led with project_slug for it (run_event_tool_idx
-- is partial on type), so each purge scanned the table. Only rows still
-- holding that text enter the index, so a repeat purge and a telemetry
-- project cost nothing. 0012 is reserved for TE-01.
CREATE INDEX IF NOT EXISTS run_event_standard_idx ON run_event (project_slug)
    WHERE target IS NOT NULL OR cmd_head IS NOT NULL OR subject IS NOT NULL OR description IS NOT NULL;
