-- TE-01: input context attributed by source class, in estimated tokens. NULL
-- means unattributed: a row shipped before TE-01, or a transcript the edge
-- could not rebuild (ctx_method = 'none'). The edge sends counts only.
ALTER TABLE api_usage
    ADD COLUMN IF NOT EXISTS ctx_method      TEXT CHECK (ctx_method IN ('chain', 'none')),
    ADD COLUMN IF NOT EXISTS ctx_system      INTEGER CHECK (ctx_system >= 0),
    ADD COLUMN IF NOT EXISTS ctx_tools       INTEGER CHECK (ctx_tools >= 0),
    ADD COLUMN IF NOT EXISTS ctx_claude_md   INTEGER CHECK (ctx_claude_md >= 0),
    ADD COLUMN IF NOT EXISTS ctx_skills      INTEGER CHECK (ctx_skills >= 0),
    ADD COLUMN IF NOT EXISTS ctx_lessons     INTEGER CHECK (ctx_lessons >= 0),
    ADD COLUMN IF NOT EXISTS ctx_file_read   INTEGER CHECK (ctx_file_read >= 0),
    ADD COLUMN IF NOT EXISTS ctx_tool_output INTEGER CHECK (ctx_tool_output >= 0),
    ADD COLUMN IF NOT EXISTS ctx_brief       INTEGER CHECK (ctx_brief >= 0),
    ADD COLUMN IF NOT EXISTS ctx_handback    INTEGER CHECK (ctx_handback >= 0),
    ADD COLUMN IF NOT EXISTS ctx_assistant   INTEGER CHECK (ctx_assistant >= 0);

-- 'chain' carries all ten classes; 'none' and NULL carry none.
ALTER TABLE api_usage DROP CONSTRAINT IF EXISTS api_usage_ctx_shape_check;
ALTER TABLE api_usage ADD CONSTRAINT api_usage_ctx_shape_check CHECK (CASE WHEN ctx_method = 'chain'
    THEN num_nulls(ctx_system, ctx_tools, ctx_claude_md, ctx_skills, ctx_lessons, ctx_file_read, ctx_tool_output, ctx_brief, ctx_handback, ctx_assistant) = 0
    ELSE num_nonnulls(ctx_system, ctx_tools, ctx_claude_md, ctx_skills, ctx_lessons, ctx_file_read, ctx_tool_output, ctx_brief, ctx_handback, ctx_assistant) = 0 END);
