CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS host (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    kind       TEXT NOT NULL CHECK (kind IN ('mac', 'homelab', 'cloud')),
    last_seen  TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS project (
    slug        TEXT PRIMARY KEY,
    root_path   TEXT NOT NULL,
    aliases     TEXT[] NOT NULL DEFAULT '{}',
    tier        TEXT NOT NULL DEFAULT 'standard'
                CHECK (tier IN ('off', 'telemetry', 'standard', 'full')),
    policy_id   TEXT,
    host_id     TEXT REFERENCES host (id),
    first_seen  TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen   TIMESTAMPTZ NOT NULL DEFAULT now()
);
