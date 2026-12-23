-- ULT-MA2: raw sanitized session turns, one row per thing a person typed, an
-- agent's final text of an exchange, or a subagent's handback report. Tool
-- calls, tool results, thinking and harness blocks never reach this table:
-- the edge drops them and the brain re-scans what arrives.
-- uid is a hash of project, role, time and text, so a transcript that is
-- rewritten or copied into a resumed session inserts nothing twice.
-- seq is the byte offset of the line in its transcript: order inside a run.
-- 0027 belongs to another item; nothing here depends on it or on 0028.
-- The brain inserts, never rewrites, and deletes only for the operator's
-- purge and the retention sweep.
-- turn_purge holds what was purged as a rule, never as text: without it a
-- backfill, or a pass that lost its state, would store the turns again.
-- turn_tombstone keeps the uid of each purged turn, a hash: a resumed session
-- copies old lines under its own id, which no rule on the old one covers.
-- text, tsv and sha take no statistics: ANALYZE keeps samples of a column,
-- pg_stats shows them to the read role, and they outlive the rows.
-- additive: yes
-- Reversal, both lines, or a later deploy skips this file:
-- DROP TABLE turn, turn_purge, turn_tombstone;
-- DELETE FROM schema_migrations WHERE version = 29;
CREATE TABLE IF NOT EXISTS turn (
    id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    uid        TEXT NOT NULL UNIQUE CHECK (uid ~ '^[0-9a-f]{64}$'),
    project    TEXT NOT NULL CHECK (project ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    session_id TEXT NOT NULL CHECK (session_id ~ '^[A-Za-z0-9._-]{1,128}$'),
    run_id     TEXT NOT NULL CHECK (run_id ~ '^[A-Za-z0-9._-]{1,128}$'),
    seq        BIGINT NOT NULL CHECK (seq >= 0),
    role       TEXT NOT NULL CHECK (role IN ('human', 'final', 'handback')),
    origin     TEXT NOT NULL CHECK (origin IN ('typed', 'pasted', 'agent')),
    status     TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'quarantined')),
    ts         TIMESTAMPTZ NOT NULL,
    text       TEXT NOT NULL CHECK (char_length(text) BETWEEN 1 AND 8192),
    sha        TEXT NOT NULL CHECK (sha ~ '^[0-9a-f]{64}$'),
    tsv        tsvector GENERATED ALWAYS AS (to_tsvector('simple'::regconfig, text)) STORED,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((role = 'human') = (origin <> 'agent'))
);
ALTER TABLE turn ALTER COLUMN text SET STATISTICS 0, ALTER COLUMN tsv SET STATISTICS 0, ALTER COLUMN sha SET STATISTICS 0;
CREATE INDEX IF NOT EXISTS turn_run_idx ON turn (session_id, run_id, seq);
CREATE INDEX IF NOT EXISTS turn_project_ts_idx ON turn (project, ts);
CREATE INDEX IF NOT EXISTS turn_tsv_idx ON turn USING gin (tsv);
CREATE TABLE IF NOT EXISTS turn_purge (
    id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    session_id TEXT CHECK (session_id ~ '^[A-Za-z0-9._-]{1,128}$'),
    project    TEXT CHECK (project ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    before     TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (session_id IS NULL OR project IS NULL)
);
CREATE TABLE IF NOT EXISTS turn_tombstone (
    uid TEXT PRIMARY KEY CHECK (uid ~ '^[0-9a-f]{64}$')
);
REVOKE ALL ON turn, turn_purge, turn_tombstone FROM ultron_app, ultron_ro;
GRANT SELECT, INSERT, DELETE ON turn TO ultron_app;
GRANT SELECT, INSERT ON turn_purge, turn_tombstone TO ultron_app;
GRANT SELECT ON turn, turn_purge TO ultron_ro;
