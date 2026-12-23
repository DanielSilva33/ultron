-- ULT-22a: the memory store. The journal under ULTRON_HOME/memory/journal is
-- the truth; these tables are its projection and `ultron memory replay`
-- rebuilds them. seq is the journal line that last touched the row.
CREATE TABLE IF NOT EXISTS memory (
    id               TEXT PRIMARY KEY CHECK (id ~ '^mem_[0-9A-HJKMNP-TV-Z]{26}$'),
    seq              BIGINT NOT NULL CHECK (seq > 0),
    kind             TEXT NOT NULL
        CHECK (kind IN ('decision', 'fact', 'preference', 'lesson', 'procedure', 'episode')),
    scope            TEXT NOT NULL
        CHECK (scope ~ '^((project|shared):[a-z0-9][a-z0-9._-]{0,63}|global)$'),
    title            TEXT NOT NULL CHECK (char_length(title) BETWEEN 1 AND 120 AND title !~ '[[:cntrl:]]'),
    body             TEXT NOT NULL,
    lang             TEXT NOT NULL CHECK (lang ~ '^[a-z]{2}(-[A-Z]{2})?$'),
    content_hash     BYTEA NOT NULL CHECK (octet_length(content_hash) = 32),
    origin           TEXT NOT NULL
        CHECK (origin IN ('operator', 'orchestrator', 'agent', 'harvester', 'import')),
    tier             TEXT NOT NULL CHECK (tier IN ('operator', 'curated', 'record', 'quarantined')),
    status           TEXT NOT NULL
        CHECK (status IN ('proposed', 'active', 'superseded', 'rejected', 'retired')),
    -- true only for a write proven to come from a human; nothing sets it yet.
    attested         BOOLEAN NOT NULL DEFAULT false,
    author_principal TEXT NOT NULL CHECK (author_principal ~ '^class:(edge|agent|operator)$'),
    source_run_id    TEXT CHECK (char_length(source_run_id) BETWEEN 1 AND 128),
    source_item      TEXT CHECK (char_length(source_item) BETWEEN 1 AND 64),
    source_ref       TEXT CHECK (char_length(source_ref) BETWEEN 1 AND 300),
    evidence         TEXT CHECK (char_length(evidence) BETWEEN 1 AND 200),
    recorded_at      TIMESTAMPTZ NOT NULL,
    valid_from       TIMESTAMPTZ NOT NULL,
    valid_to         TIMESTAMPTZ,
    verified_at      TIMESTAMPTZ,
    superseded_by    TEXT REFERENCES memory (id) ON DELETE SET NULL DEFERRABLE INITIALLY DEFERRED,
    tags             TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(tags) <= 16),
    paths            TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(paths) <= 16),
    pinned           BOOLEAN NOT NULL DEFAULT false,
    hits             BIGINT NOT NULL DEFAULT 0 CHECK (hits >= 0),
    last_used_at     TIMESTAMPTZ,
    anchor_path      TEXT CHECK (char_length(anchor_path) BETWEEN 1 AND 512),
    anchor_hash      TEXT CHECK (anchor_hash ~ '^[0-9a-f]{64}$'),
    CHECK (char_length(body) BETWEEN 1 AND
           CASE WHEN kind IN ('lesson', 'fact', 'preference') THEN 600 ELSE 2000 END),
    CHECK (valid_to IS NULL OR valid_to >= valid_from),
    CHECK (status <> 'active' OR valid_to IS NULL),
    CHECK (superseded_by IS NULL OR (status = 'superseded' AND superseded_by <> id))
);

-- One active memory per normalised body in a scope and kind: the dedup key,
-- and the index its lookup reads.
CREATE UNIQUE INDEX IF NOT EXISTS memory_active_content_idx
    ON memory (scope, kind, content_hash) WHERE status = 'active';

-- Identity, content and provenance never change: an edit is a new memory
-- that supersedes (13-p4 §4, "trust escalation by edit"). ultron_app does
-- not own the table, so it cannot drop the trigger.
CREATE OR REPLACE FUNCTION memory_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.id, NEW.kind, NEW.scope, NEW.title, NEW.body, NEW.lang, NEW.content_hash, NEW.origin,
        NEW.attested, NEW.author_principal, NEW.source_run_id, NEW.source_item, NEW.source_ref,
        NEW.evidence, NEW.recorded_at, NEW.valid_from)
       IS DISTINCT FROM
       (OLD.id, OLD.kind, OLD.scope, OLD.title, OLD.body, OLD.lang, OLD.content_hash, OLD.origin,
        OLD.attested, OLD.author_principal, OLD.source_run_id, OLD.source_item, OLD.source_ref,
        OLD.evidence, OLD.recorded_at, OLD.valid_from) THEN
        RAISE EXCEPTION 'memory %: identity, content and provenance are immutable', OLD.id
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS memory_immutable ON memory;
CREATE TRIGGER memory_immutable BEFORE UPDATE ON memory
    FOR EACH ROW EXECUTE FUNCTION memory_immutable();

CREATE TABLE IF NOT EXISTS memory_link (
    from_id TEXT NOT NULL REFERENCES memory (id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    to_id   TEXT NOT NULL REFERENCES memory (id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    kind    TEXT NOT NULL
        CHECK (kind IN ('supersedes', 'duplicate_of', 'derived_from', 'relates_to', 'contradicts')),
    seq     BIGINT NOT NULL CHECK (seq > 0),
    PRIMARY KEY (from_id, to_id, kind),
    CHECK (from_id <> to_id)
);
CREATE INDEX IF NOT EXISTS memory_link_to_idx ON memory_link (to_id);

-- The journal line the projection has applied, with its chain sum: the
-- witness that shows a journal cut short or rewritten.
CREATE TABLE IF NOT EXISTS memory_journal_head (
    one        BOOLEAN PRIMARY KEY DEFAULT true CHECK (one),
    seq        BIGINT NOT NULL CHECK (seq >= 0),
    sum        TEXT NOT NULL CHECK (sum ~ '^([0-9a-f]{64})?$'),
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO memory_journal_head (seq, sum) VALUES (0, '') ON CONFLICT DO NOTHING;

-- DELETE on memory only: purge removes a row, replay empties the projection.
-- The link cascade runs with the owner's rights. The rows are a projection,
-- so a deleted row comes back with `ultron memory replay`.
GRANT SELECT, INSERT, UPDATE ON memory, memory_link TO ultron_app;
GRANT DELETE ON memory TO ultron_app;
GRANT SELECT, UPDATE ON memory_journal_head TO ultron_app;
GRANT SELECT ON memory, memory_link, memory_journal_head TO ultron_ro;
