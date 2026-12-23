-- ULT-IT1: the item belongs to the run, not to the session: one session
-- runs a dozen of them. item_ref is the id the run names (its Agent call's
-- description, else its worktree, else the folder it cds into), item_id the
-- same id once it is a row of item. item_key orders the sources (rank, then
-- the event key); the lowest wins, so arrival order never matters.
-- session.item is no longer read or written; a later migration drops it.
-- Reversal: ALTER TABLE agent_run DROP COLUMN item_ref, DROP COLUMN item_id,
-- DROP COLUMN item_key, DROP COLUMN round (their indexes go with them);
-- CREATE INDEX api_usage_agent_idx ON api_usage (agent_id) WHERE agent_id IS NOT NULL;
-- DROP INDEX api_usage_agent_tokens_idx, api_usage_main_tokens_idx;
-- ALTER TABLE api_usage RESET (autovacuum_vacuum_insert_scale_factor, autovacuum_vacuum_scale_factor);
-- DELETE FROM schema_migrations WHERE version = 28. session.item stays stale.
SET LOCAL lock_timeout = '5s';
ALTER TABLE agent_run
    ADD COLUMN IF NOT EXISTS item_ref TEXT,
    ADD COLUMN IF NOT EXISTS item_id  TEXT REFERENCES item (id),
    ADD COLUMN IF NOT EXISTS item_key TEXT COLLATE "C",
    ADD COLUMN IF NOT EXISTS round    TEXT CHECK (char_length(round) <= 160);

-- The board: an item's runs, newest first.
CREATE INDEX IF NOT EXISTS agent_run_item_idx ON agent_run (item_id, started_at, id) WHERE item_id IS NOT NULL;
-- The runs still waiting for their item's row: a new item takes its own, the
-- reaper's tick the ones that raced it.
CREATE INDEX IF NOT EXISTS agent_run_item_ref_idx ON agent_run (item_ref) WHERE item_ref IS NOT NULL AND item_id IS NULL;

-- A run's token sum from an index alone: the board adds up every run of
-- every item it lists. One index per kind of run, as runSelect picks rows;
-- the first answers every probe of the plain agent index it replaces.
CREATE INDEX IF NOT EXISTS api_usage_agent_tokens_idx ON api_usage (agent_id)
    INCLUDE (input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens) WHERE agent_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS api_usage_main_tokens_idx ON api_usage (session_id)
    INCLUDE (input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens) WHERE agent_id IS NULL;
DROP INDEX IF EXISTS api_usage_agent_idx;
-- An index-only scan reads the heap for every page no vacuum has marked: at
-- the default 20% of new rows that is most of the live runs.
ALTER TABLE api_usage SET (autovacuum_vacuum_insert_scale_factor = 0.02, autovacuum_vacuum_scale_factor = 0.02);
