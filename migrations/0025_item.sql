-- ULT-C1: the work item as a row (board v0). item is the projection of
-- item_event: every write is one journaled event that domain.Item.Apply
-- accepted, so a fold of item_event rebuilds item (domain.ReplayItems).
-- Reversal: DROP TABLE item_event, item_counter, item (nothing else
-- references them), then CREATE INDEX session_item_seen_idx ON session
-- (last_seen) WHERE item IS NOT NULL, then DELETE FROM schema_migrations
-- WHERE version = 25, or a later deploy skips this file.

CREATE TABLE IF NOT EXISTS item (
    id            TEXT PRIMARY KEY CHECK (id ~ '^[A-Z]{2,8}(-[A-Za-z0-9]{1,12}){1,3}$'),
    project       TEXT NOT NULL CHECK (project ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    kind          TEXT NOT NULL CHECK (kind IN ('task', 'epic')),
    parent        TEXT REFERENCES item (id),
    title         TEXT NOT NULL CHECK (char_length(title) BETWEEN 1 AND 160),
    goal          TEXT NOT NULL DEFAULT '' CHECK (char_length(goal) <= 4000),
    context       TEXT NOT NULL DEFAULT '' CHECK (char_length(context) <= 4000),
    accept        TEXT NOT NULL DEFAULT '' CHECK (char_length(accept) <= 4000),
    out_of_scope  TEXT NOT NULL DEFAULT '' CHECK (char_length(out_of_scope) <= 4000),
    state         TEXT NOT NULL CHECK (state IN ('proposed', 'backlog', 'ready', 'running', 'review',
                      'landing', 'watching', 'done', 'blocked', 'dropped')),
    priority      SMALLINT NOT NULL DEFAULT 2 CHECK (priority BETWEEN 0 AND 3),
    ord           INTEGER NOT NULL DEFAULT 0,
    deps          TEXT[] NOT NULL DEFAULT '{}',
    touches       TEXT[] NOT NULL DEFAULT '{}',
    source_kind   TEXT,
    source_external_id TEXT,
    source_url    TEXT,
    origin_trust  TEXT NOT NULL CHECK (origin_trust IN ('operator', 'agent', 'code')),
    class         TEXT CHECK (class ~ '^[a-z0-9][a-z0-9._-]{0,31}$'),
    -- Names from the project's operator-owned config, never a command.
    checks        TEXT[] NOT NULL DEFAULT '{}'
                      CHECK (array_to_string(checks, ' ') ~ '^([a-z0-9][a-z0-9._-]{0,63}( |$))*$'
                             -- one name per element: {"a b"} joins like {a,b}
                             AND cardinality(string_to_array(array_to_string(checks, ' '), ' ')) = cardinality(checks)),
    spec_ref      TEXT,
    max_attempts  SMALLINT NOT NULL DEFAULT 3 CHECK (max_attempts BETWEEN 1 AND 10),
    budget_tokens BIGINT CHECK (budget_tokens >= 0),
    claim_gen     BIGINT NOT NULL DEFAULT 0,
    -- The last block: current while state = 'blocked'. block_count counts
    -- blocks of the same kind in a row.
    block_kind    TEXT CHECK (block_kind IN ('dependency', 'needs_input', 'capability', 'transient', 'approval')),
    block_reason  TEXT,
    block_count   INTEGER NOT NULL DEFAULT 0,
    -- The state the last block found: an unblock goes back to it.
    block_from    TEXT CHECK (block_from IN ('backlog', 'ready', 'running', 'review', 'landing', 'watching')),
    -- The operator's add or approve, the only two that set it.
    approved_at   TIMESTAMPTZ,
    run_after     TIMESTAMPTZ,
    branch        TEXT,
    base          TEXT,
    worktree      TEXT,
    pr_url        TEXT,
    landed_sha    TEXT CHECK (landed_sha ~ '^[0-9a-f]{40}$'),
    landed_at     TIMESTAMPTZ,
    land_attempts INTEGER NOT NULL DEFAULT 0,
    land_retry_at TIMESTAMPTZ,
    dedup_key     TEXT CHECK (char_length(dedup_key) BETWEEN 1 AND 200),
    created_at    TIMESTAMPTZ NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL,
    last_seq      BIGINT NOT NULL,
    -- A card closes on proof, never on a message.
    CHECK (state <> 'done' OR landed_sha IS NOT NULL),
    CONSTRAINT item_block_from CHECK (state <> 'blocked' OR block_from IS NOT NULL),
    -- Nothing is worked on without the operator's yes and a whole spec.
    CONSTRAINT item_worked CHECK (state IN ('proposed', 'backlog', 'blocked', 'dropped')
           OR (approved_at IS NOT NULL AND goal <> '' AND accept <> '' AND class IS NOT NULL AND cardinality(checks) > 0)),
    CHECK (kind = 'task' OR state IN ('proposed', 'backlog', 'dropped'))
);

-- The board of one project: live items in queue order, then the last done.
CREATE INDEX IF NOT EXISTS item_board_idx ON item (project, priority, ord, created_at, id) WHERE state NOT IN ('done', 'dropped');
CREATE INDEX IF NOT EXISTS item_done_idx ON item (project, updated_at DESC, id) WHERE state = 'done';
-- `item next`: the head of a project's ready queue.
CREATE INDEX IF NOT EXISTS item_ready_idx ON item (project, priority, ord, created_at, id) WHERE state = 'ready';
-- An epic's progress walks parent links.
CREATE INDEX IF NOT EXISTS item_parent_idx ON item (parent) WHERE parent IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS item_dedup_idx ON item (project, dedup_key) WHERE dedup_key IS NOT NULL;
-- Who waits on an id: a dependency that lands promotes its dependents.
CREATE INDEX IF NOT EXISTS item_deps_idx ON item USING gin (deps);

-- The journal. seq is the replay order; the row lock on item orders the
-- events of one item.
CREATE TABLE IF NOT EXISTS item_event (
    seq        BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    item_id    TEXT NOT NULL REFERENCES item (id) DEFERRABLE INITIALLY DEFERRED,
    op         TEXT NOT NULL CHECK (op IN ('add', 'propose', 'approve', 'ready', 'claim', 'review', 'land',
                   'watch', 'done', 'block', 'unblock', 'drop', 'set', 'git')),
    by         TEXT NOT NULL CHECK (by IN ('operator', 'agent', 'brain')),
    channel    TEXT NOT NULL CHECK (channel ~ '^[a-z][a-z0-9_-]{0,15}$'),
    from_state TEXT,
    to_state   TEXT NOT NULL,
    data       JSONB NOT NULL,
    at         TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS item_event_item_idx ON item_event (item_id, seq);
-- The agents' proposal quota: per day, and per run.
CREATE INDEX IF NOT EXISTS item_event_proposal_idx ON item_event (at) WHERE op = 'propose' AND by = 'agent';
CREATE INDEX IF NOT EXISTS item_event_run_idx ON item_event ((data->>'run')) WHERE op = 'propose' AND by = 'agent';

-- Next number of a project's generated ids (<PREFIX>-<n>).
CREATE TABLE IF NOT EXISTS item_counter (
    project TEXT PRIMARY KEY,
    n       BIGINT NOT NULL CHECK (n > 0)
);

-- Only the board read it, when the board was derived from sessions.
-- It locks session out, and a pg_dump can hold that off: fail the migration
-- rather than queue every session write behind it.
SET LOCAL lock_timeout = '5s';
DROP INDEX IF EXISTS session_item_seen_idx;

-- The journal is append-only for the brain. The REVOKE is a belt: 0003
-- already dropped the default UPDATE.
REVOKE UPDATE ON item_event FROM ultron_app;
GRANT SELECT, INSERT ON item_event TO ultron_app;
GRANT SELECT, INSERT, UPDATE ON item, item_counter TO ultron_app;
GRANT SELECT ON item, item_event TO ultron_ro;
