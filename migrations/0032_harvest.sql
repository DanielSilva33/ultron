-- ULT-MA3: one row per harvest pass that reached the brain, stored rows or
-- not: what makes a repeated pass a no-op, and what the weekly report counts
-- refusals from. The memory rows themselves are in the journal and carry the
-- batch as a tag; nothing here is needed to rebuild them, and no text is
-- kept. The brain inserts and never rewrites.
-- The index serves the day's budget, the batch lookup and the report: rows
-- of this origin are few among all.
-- additive: yes
-- Reversal, all three lines, or a later deploy skips this file. A brain from
-- before this one refuses a journal that holds a harvest or undo line, so
-- roll back only while none was written:
-- DROP TABLE harvest_batch;
-- DROP INDEX memory_harvest_idx;
-- DELETE FROM schema_migrations WHERE version = 32;
CREATE TABLE IF NOT EXISTS harvest_batch (
    id         TEXT PRIMARY KEY CHECK (id ~ '^[0-9a-f]{12}$'),
    project    TEXT NOT NULL CHECK (project ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    session_id TEXT NOT NULL CHECK (session_id ~ '^[A-Za-z0-9._-]{1,128}$'),
    at         TIMESTAMPTZ NOT NULL,
    turns      INTEGER NOT NULL CHECK (turns > 0),
    stored     INTEGER NOT NULL CHECK (stored BETWEEN 0 AND 8),
    dropped    JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(dropped) = 'object')
);
CREATE INDEX IF NOT EXISTS harvest_batch_at_idx ON harvest_batch (at);
CREATE INDEX IF NOT EXISTS memory_harvest_idx ON memory (recorded_at) WHERE origin = 'harvester';
REVOKE ALL ON harvest_batch FROM ultron_app, ultron_ro;
GRANT SELECT, INSERT ON harvest_batch TO ultron_app;
GRANT SELECT ON harvest_batch TO ultron_ro;
