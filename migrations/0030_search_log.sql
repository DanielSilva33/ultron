-- ULT-AUD1a: what was searched and what was then opened, so the weekly line
-- can say whether memory helps and the misses can feed the private eval set.
-- additive: yes
-- search_log is one answered search: the query as typed (flagged: the scanner
-- hit it, and query holds the rule's name, never the text), the ids it listed
-- in rank order with their class, never a title or a snippet. query_key is
-- domain.QueryKey of query: near-equal queries share it.
-- get_log is one answered get: search_id is the search it follows (same
-- project, same session or else same caller, at most 30 minutes before) and
-- rank its place there, null when that search did not list it.
-- Rows are never updated. They leave by the retention sweep
-- (ULTRON_SEARCH_LOG_DAYS) or by the operator's purge of one project.
-- Reversal: DROP TABLE get_log, search_log (nothing else references them),
-- then DELETE FROM schema_migrations WHERE version = 30.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS search_log (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at             TIMESTAMPTZ NOT NULL,
    project        TEXT NOT NULL CHECK (project = '_other' OR project ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    caller         TEXT NOT NULL CHECK (caller IN ('agent', 'operator', 'hook', 'ui')),
    session        TEXT CHECK (char_length(session) BETWEEN 1 AND 128),
    degraded       TEXT CHECK (degraded <> ''),
    query          TEXT NOT NULL CHECK (octet_length(query) BETWEEN 1 AND 1024),
    flagged        BOOLEAN NOT NULL DEFAULT false,
    query_key      TEXT NOT NULL,
    k              SMALLINT NOT NULL CHECK (k BETWEEN 1 AND 20),
    result_ids     TEXT[] NOT NULL,
    result_classes TEXT[] NOT NULL CHECK (result_classes <@ ARRAY['doc', 'memory', 'turn']),
    latency_ms     REAL NOT NULL CHECK (latency_ms >= 0),
    CHECK (cardinality(result_ids) = cardinality(result_classes) AND cardinality(result_ids) <= k)
);
CREATE INDEX IF NOT EXISTS search_log_project_idx ON search_log (project, at DESC, id DESC);
CREATE INDEX IF NOT EXISTS search_log_at_idx ON search_log (at DESC, id DESC);

CREATE TABLE IF NOT EXISTS get_log (
    id        BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at        TIMESTAMPTZ NOT NULL,
    project   TEXT NOT NULL CHECK (project = '_other' OR project ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    caller    TEXT NOT NULL CHECK (caller IN ('agent', 'operator', 'hook', 'ui')),
    session   TEXT CHECK (char_length(session) BETWEEN 1 AND 128),
    what      TEXT NOT NULL CHECK (octet_length(what) BETWEEN 1 AND 1100),
    class     TEXT NOT NULL CHECK (class IN ('doc', 'memory', 'turn')),
    search_id BIGINT REFERENCES search_log (id) ON DELETE CASCADE,
    rank      SMALLINT CHECK (rank >= 1),
    CHECK (rank IS NULL OR search_id IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS get_log_search_idx ON get_log (search_id);
CREATE INDEX IF NOT EXISTS get_log_project_idx ON get_log (project, at);
CREATE INDEX IF NOT EXISTS get_log_at_idx ON get_log (at);

-- No statistics on what was asked and opened: pg_stats, which the read role
-- sees, would keep samples of it past a purge.
ALTER TABLE search_log ALTER COLUMN query SET STATISTICS 0, ALTER COLUMN query_key SET STATISTICS 0, ALTER COLUMN result_ids SET STATISTICS 0;
ALTER TABLE get_log ALTER COLUMN what SET STATISTICS 0;

-- The REVOKE is a belt: 0003 already took the default privileges back.
REVOKE UPDATE ON search_log, get_log FROM ultron_app;
GRANT SELECT, INSERT, DELETE ON search_log, get_log TO ultron_app;
GRANT SELECT ON search_log, get_log TO ultron_ro;
