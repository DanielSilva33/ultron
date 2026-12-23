-- ULT-A1: signals. One row per (project, kind, fingerprint) that code saw
-- recur; a rule of domain.SignalRules files a proposed item for it and
-- item_id points at the last one filed. signal_rule_off holds each time the
-- kill rule turned a rule off: the brain inserts, and only the operator
-- turns the rule on again, by setting on_at on the open row (never by
-- deleting it: the row is what the rule's next record is counted from).
-- gate_result holds what a gate run proved for an item at one sha; the brain
-- inserts and never changes a row. gate_head holds one row per green or red
-- post: the newest names the item's gated head, so a sha posted again is the
-- head again. review holds each verdict on a gated head. Both insert-only.
-- New tables and indexes only: no existing row, column or grant changes.
-- additive: yes
-- Reversal: DROP TABLE signal, signal_rule_off, gate_result, gate_head, review; DROP INDEX
-- item_signal_closed_idx, item_event_signal_agent_idx; then DELETE FROM
-- schema_migrations WHERE version = 27, or a later deploy skips this file.

CREATE TABLE IF NOT EXISTS signal (
    project      TEXT NOT NULL,
    kind         TEXT NOT NULL,
    fingerprint  TEXT NOT NULL CHECK (char_length(fingerprint) BETWEEN 1 AND 80),
    first_seen   TIMESTAMPTZ NOT NULL,
    last_seen    TIMESTAMPTZ NOT NULL,
    count        BIGINT NOT NULL DEFAULT 1 CHECK (count > 0),
    -- ids of what showed it (a run, a gate result), never text
    evidence     TEXT[] NOT NULL DEFAULT '{}',
    origin_trust TEXT NOT NULL CHECK (origin_trust IN ('operator', 'agent', 'code')),
    item_id      TEXT REFERENCES item (id),
    prior_items  TEXT[] NOT NULL DEFAULT '{}',
    -- why the last observation filed nothing
    held         TEXT,
    PRIMARY KEY (project, kind, fingerprint)
);

CREATE TABLE IF NOT EXISTS signal_rule_off (
    id     BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind   TEXT NOT NULL,
    at     TIMESTAMPTZ NOT NULL,
    landed INT NOT NULL,
    of     INT NOT NULL,
    -- when the operator turned the rule on again; NULL while it is off.
    -- The rule is then judged only on items closed after it.
    on_at  TIMESTAMPTZ
);

-- A rule is off once at a time; the same index reads its last on_at.
CREATE UNIQUE INDEX IF NOT EXISTS signal_rule_off_open_idx ON signal_rule_off (kind) WHERE on_at IS NULL;
CREATE INDEX IF NOT EXISTS signal_rule_off_kind_idx ON signal_rule_off (kind, on_at);

-- The kill rule reads a rule's last closed items.
CREATE INDEX IF NOT EXISTS item_signal_closed_idx ON item (updated_at DESC, id)
    WHERE source_kind = 'signal' AND state IN ('done', 'dropped');

-- The agent quota counts the items filed for a signal an agent reported.
CREATE INDEX IF NOT EXISTS item_event_signal_agent_idx ON item_event (at)
    WHERE op = 'propose' AND by = 'brain' AND data->>'origin_trust' = 'agent';

REVOKE ALL ON signal_rule_off FROM ultron_app;
GRANT SELECT, INSERT, UPDATE ON signal TO ultron_app;
GRANT SELECT, INSERT ON signal_rule_off TO ultron_app;
GRANT SELECT ON signal, signal_rule_off TO ultron_ro;

CREATE TABLE IF NOT EXISTS gate_result (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    item_id     TEXT NOT NULL REFERENCES item (id),
    sha         TEXT NOT NULL CHECK (sha ~ '^[0-9a-f]{40}$'),
    outcome     TEXT NOT NULL CHECK (outcome IN ('green', 'red', 'not_run')),
    exit_code   INT NOT NULL,
    duration_ms BIGINT NOT NULL CHECK (duration_ms >= 0),
    -- the last lines of the run, secret scanned
    tail        TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(tail) <= 40),
    check_name  TEXT NOT NULL,
    at          TIMESTAMPTZ NOT NULL,
    -- what the edge says it ran: the command, and the sha256 of the check's
    -- config block. The brain cannot verify either; an audit reads them.
    argv          TEXT[] NOT NULL CHECK (cardinality(argv) BETWEEN 1 AND 64),
    config_digest TEXT NOT NULL CHECK (config_digest ~ '^[0-9a-f]{64}$'),
    CHECK ((outcome = 'green') = (exit_code = 0) OR outcome = 'not_run')
);

-- One verdict per (item, sha, check): an item with two checks needs both
-- at its head. A run that did not happen takes no slot.
CREATE UNIQUE INDEX IF NOT EXISTS gate_result_decided_idx ON gate_result (item_id, sha, check_name)
    WHERE outcome <> 'not_run';

-- 0002's default privileges grant every verb: narrow before granting.
REVOKE ALL ON gate_result FROM ultron_app;
GRANT SELECT, INSERT ON gate_result TO ultron_app;
GRANT SELECT ON gate_result TO ultron_ro;

-- A check keeps its first verdict at a sha, so the newest gate_result row is
-- not the head once a sha is posted again: each post says it here.
CREATE TABLE IF NOT EXISTS gate_head (
    id      BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    item_id TEXT NOT NULL REFERENCES item (id),
    sha     TEXT NOT NULL CHECK (sha ~ '^[0-9a-f]{40}$'),
    at      TIMESTAMPTZ NOT NULL
);

-- The newest row of an item names its gated head: what a verdict is bound to.
CREATE INDEX IF NOT EXISTS gate_head_item_idx ON gate_head (item_id, id DESC);

REVOKE ALL ON gate_head FROM ultron_app;
GRANT SELECT, INSERT ON gate_head TO ultron_app;
GRANT SELECT ON gate_head TO ultron_ro;

CREATE TABLE IF NOT EXISTS review (
    id       BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    item_id  TEXT NOT NULL REFERENCES item (id),
    sha      TEXT NOT NULL CHECK (sha ~ '^[0-9a-f]{40}$'),
    verdict  TEXT NOT NULL CHECK (verdict IN ('approve', 'changes')),
    -- who gave it: a run, a name, or the token class
    reviewer TEXT NOT NULL CHECK (char_length(reviewer) BETWEEN 1 AND 128),
    at       TIMESTAMPTZ NOT NULL
);

-- The newest verdict of an item.
CREATE INDEX IF NOT EXISTS review_item_idx ON review (item_id, id DESC);

REVOKE ALL ON review FROM ultron_app;
GRANT SELECT, INSERT ON review TO ultron_app;
GRANT SELECT ON review TO ultron_ro;
