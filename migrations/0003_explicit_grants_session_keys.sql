-- Grants become explicit (ULT-04 review m3): a table is open to ultron_app or
-- ultron_ro only once its own migration grants it.
ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE SELECT, INSERT, UPDATE ON TABLES FROM ultron_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE USAGE, SELECT ON SEQUENCES FROM ultron_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE SELECT ON TABLES FROM ultron_ro;

-- Session attributes keyed on (ts, event_id) so arrival order cannot change
-- them (ULT-04 review m4). A key is "<ts UTC, 9 fractional digits> <event id>";
-- model, effort and perm follow the latest key, source and cwd (with repo and
-- item) the earliest. Rows projected before this migration get key '', so
-- their values keep the earliest slot and yield the latest one.
ALTER TABLE session
    ADD COLUMN IF NOT EXISTS model_key  TEXT COLLATE "C",
    ADD COLUMN IF NOT EXISTS effort_key TEXT COLLATE "C",
    ADD COLUMN IF NOT EXISTS perm_key   TEXT COLLATE "C",
    ADD COLUMN IF NOT EXISTS source_key TEXT COLLATE "C",
    ADD COLUMN IF NOT EXISTS cwd_key    TEXT COLLATE "C";

UPDATE session SET
    model_key  = CASE WHEN model  IS NOT NULL THEN '' END,
    effort_key = CASE WHEN effort IS NOT NULL THEN '' END,
    perm_key   = CASE WHEN perm   IS NOT NULL THEN '' END,
    source_key = CASE WHEN source IS NOT NULL THEN '' END,
    cwd_key    = CASE WHEN cwd    IS NOT NULL THEN '' END
WHERE model_key IS NULL AND effort_key IS NULL AND perm_key IS NULL AND source_key IS NULL AND cwd_key IS NULL;
