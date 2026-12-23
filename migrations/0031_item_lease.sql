-- ULT-A1e: a claim is a lease. A running item nobody touched for the lease
-- (its updated_at is the clock, so every move renews it) and with no run
-- or gate verdict seen in it
-- goes back to the queue: attempts counts those, and at max_attempts the item
-- blocks. Two journal verbs, both the brain's: renew and expire. The CHECK
-- only widens and the column has a default, so the image before this one keeps
-- reading and writing. It drops and adds a CHECK again, so it is not marked
-- additive: the operator names it with --allow-migration.
-- main_gate holds what a gate run proved for a project's main branch at one
-- sha; insert-only, kept for good. A red one raises the gate-red-main signal
-- with the trust of the token that posted it, so origin_trust takes 'edge'.
-- Reversal: DROP TABLE main_gate; DROP INDEX item_event_signal_edge_idx; ALTER TABLE item DROP COLUMN attempts; the wider CHECKs stay
-- (the journal is append-only and may hold both verbs and 'edge'); then DELETE FROM
-- schema_migrations WHERE version = 31, or a later deploy skips this file.
-- Applying it again starts every attempts at 0, and an operator's unblock under
-- the image before this one (a rollback of the image alone) leaves attempts as
-- it was. Both show in `ultron doctor --items` once this image runs again, and
-- the second blocks an item early. As the database owner, set it from the journal:
-- UPDATE item i SET attempts = (SELECT count(*) FROM item_event e WHERE e.item_id = i.id
-- AND e.op = 'expire' AND e.data->>'pause' IS NULL AND e.seq > coalesce((SELECT max(u.seq) FROM
-- item_event u WHERE u.item_id = i.id AND u.op = 'unblock' AND u.by = 'operator'), 0));
SET LOCAL lock_timeout = '5s';
ALTER TABLE item ADD COLUMN IF NOT EXISTS attempts SMALLINT NOT NULL DEFAULT 0 CHECK (attempts >= 0);
ALTER TABLE item_event DROP CONSTRAINT IF EXISTS item_event_op_check;
ALTER TABLE item_event ADD CONSTRAINT item_event_op_check CHECK (op IN ('add', 'propose', 'approve', 'ready',
    'claim', 'review', 'land', 'watch', 'done', 'block', 'unblock', 'drop', 'set', 'git', 'renew', 'expire'));

ALTER TABLE item DROP CONSTRAINT IF EXISTS item_origin_trust_check;
ALTER TABLE item ADD CONSTRAINT item_origin_trust_check CHECK (origin_trust IN ('operator', 'agent', 'code', 'edge'));
ALTER TABLE signal DROP CONSTRAINT IF EXISTS signal_origin_trust_check;
ALTER TABLE signal ADD CONSTRAINT signal_origin_trust_check CHECK (origin_trust IN ('operator', 'agent', 'code', 'edge'));

CREATE TABLE IF NOT EXISTS main_gate (
    id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project    TEXT NOT NULL,
    sha        TEXT NOT NULL CHECK (sha ~ '^[0-9a-f]{40}$'),
    check_name TEXT NOT NULL,
    outcome    TEXT NOT NULL CHECK (outcome IN ('green', 'red', 'not_run')),
    seconds    INT NOT NULL CHECK (seconds >= 0),
    -- the last lines of the run, secret scanned
    tail       TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(tail) <= 40),
    at         TIMESTAMPTZ NOT NULL
);

-- One verdict per (project, sha, check), so a red counts once at a sha.
CREATE UNIQUE INDEX IF NOT EXISTS main_gate_decided_idx ON main_gate (project, sha, check_name)
    WHERE outcome <> 'not_run';

-- The items filed for the edge's signals have a daily count of their own.
CREATE INDEX IF NOT EXISTS item_event_signal_edge_idx ON item_event (at)
    WHERE op = 'propose' AND by = 'brain' AND data->>'origin_trust' = 'edge';

REVOKE ALL ON main_gate FROM ultron_app;
GRANT SELECT, INSERT ON main_gate TO ultron_app;
GRANT SELECT ON main_gate TO ultron_ro;

-- Sampled tail lines would sit in pg_statistic beside the rows.
ALTER TABLE main_gate ALTER COLUMN tail SET STATISTICS 0;
ALTER TABLE gate_result ALTER COLUMN tail SET STATISTICS 0;
