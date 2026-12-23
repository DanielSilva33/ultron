-- ULT-07b: tool calls the projector closes as denied (a PreToolUse with no
-- Post/Failure by the end of its turn, or a PermissionDenied event).
-- run_event.type has no CHECK, so 'tool_denied' needs no constraint change.
ALTER TABLE agent_run ADD COLUMN IF NOT EXISTS tool_denied INTEGER NOT NULL DEFAULT 0;
