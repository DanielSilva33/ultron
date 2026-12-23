-- Runs projected from the spool (ULT-04), and the role split: the brain runs
-- as ultron_app (read/write rows, no DDL, no DELETE), doctor and reports as
-- ultron_ro. Roles are cluster-wide, so every statement tolerates a role or a
-- grant that already exists (parallel test databases share them).

ALTER TABLE project ALTER COLUMN root_path DROP NOT NULL;

CREATE TABLE IF NOT EXISTS session (
    id            TEXT PRIMARY KEY,
    project_slug  TEXT NOT NULL REFERENCES project (slug),
    host_id       TEXT NOT NULL REFERENCES host (id),
    channel       TEXT CHECK (channel IN ('terminal', 'remote_control', 'headless', 'dispatch')),
    model         TEXT,
    effort        TEXT,
    perm          TEXT,
    source        TEXT,
    cwd           TEXT,
    repo          TEXT,
    item          TEXT,
    end_reason    TEXT,
    started_at    TIMESTAMPTZ NOT NULL,
    last_seen     TIMESTAMPTZ NOT NULL,
    ended_at      TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS agent_run (
    id             TEXT PRIMARY KEY, -- agent_id, or the session id for the main run
    session_id     TEXT NOT NULL REFERENCES session (id),
    project_slug   TEXT NOT NULL REFERENCES project (slug),
    host_id        TEXT NOT NULL REFERENCES host (id),
    kind           TEXT NOT NULL CHECK (kind IN ('main', 'subagent')),
    agent_type     TEXT,
    model          TEXT,
    effort         TEXT,
    status         TEXT NOT NULL CHECK (status IN ('running', 'idle', 'done', 'limit_hit', 'failed')),
    status_at      TIMESTAMPTZ NOT NULL,
    status_event   TEXT NOT NULL,
    tool_calls     INTEGER NOT NULL DEFAULT 0,
    tool_failures  INTEGER NOT NULL DEFAULT 0,
    compactions    INTEGER NOT NULL DEFAULT 0,
    handback       TEXT,
    started_at     TIMESTAMPTZ NOT NULL,
    last_seen      TIMESTAMPTZ NOT NULL,
    ended_at       TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS agent_run_session_idx ON agent_run (session_id);

-- Unpartitioned for now: monthly partitions and the 90-day drop belong to the
-- retention item.
CREATE TABLE IF NOT EXISTS run_event (
    event_id      TEXT PRIMARY KEY,
    seq           BIGINT GENERATED ALWAYS AS IDENTITY,
    run_id        TEXT REFERENCES agent_run (id),
    session_id    TEXT REFERENCES session (id),
    project_slug  TEXT REFERENCES project (slug),
    host_id       TEXT NOT NULL REFERENCES host (id),
    ts            TIMESTAMPTZ NOT NULL,
    type          TEXT NOT NULL,
    hook          TEXT NOT NULL,
    tool          TEXT,
    tool_use      TEXT,
    subagent      TEXT,
    model         TEXT,
    effort        TEXT,
    duration_ms   BIGINT,
    in_bytes      INTEGER,
    out_bytes     INTEGER,
    exit_code     INTEGER,
    interrupted   BOOLEAN NOT NULL DEFAULT false,
    cmd_sha       TEXT,
    cmd_len       INTEGER,
    cmd_head      TEXT,
    commit_sha    TEXT,
    subject       TEXT,
    target        TEXT,
    description   TEXT,
    error_kind    TEXT,
    err           TEXT,
    hook_us       BIGINT,
    ingested_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS run_event_run_ts_idx ON run_event (run_id, ts, seq);
CREATE INDEX IF NOT EXISTS run_event_ts_idx ON run_event (ts);

CREATE TABLE IF NOT EXISTS ingest_cursor (
    host_id      TEXT NOT NULL REFERENCES host (id),
    file         TEXT NOT NULL,
    byte_offset  BIGINT NOT NULL DEFAULT 0 CHECK (byte_offset >= 0),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (host_id, file)
);

DO $$
BEGIN
    CREATE ROLE ultron_app LOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
END $$;

DO $$
BEGIN
    CREATE ROLE ultron_ro LOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
END $$;

DO $$
BEGIN
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO ultron_app, ultron_ro', current_database());
END $$;

GRANT USAGE ON SCHEMA public TO ultron_app, ultron_ro;
GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA public TO ultron_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO ultron_app;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO ultron_ro;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE ON TABLES TO ultron_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO ultron_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO ultron_ro;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON schema_migrations FROM ultron_app;
