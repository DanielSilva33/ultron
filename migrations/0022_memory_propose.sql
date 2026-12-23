-- ULT-22b1: agent proposals and flags. Both are journaled, so every column
-- here is a projection a replay rebuilds.

-- The injection lint hit at write time. Journaled, and immutable like
-- attested: ultron_app cannot clear it.
ALTER TABLE memory ADD COLUMN IF NOT EXISTS suspicious BOOLEAN NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION memory_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.id, NEW.kind, NEW.scope, NEW.title, NEW.body, NEW.lang, NEW.content_hash, NEW.origin,
        NEW.attested, NEW.author_principal, NEW.source_run_id, NEW.source_item, NEW.source_ref,
        NEW.evidence, NEW.recorded_at, NEW.valid_from, NEW.suspicious)
       IS DISTINCT FROM
       (OLD.id, OLD.kind, OLD.scope, OLD.title, OLD.body, OLD.lang, OLD.content_hash, OLD.origin,
        OLD.attested, OLD.author_principal, OLD.source_run_id, OLD.source_item, OLD.source_ref,
        OLD.evidence, OLD.recorded_at, OLD.valid_from, OLD.suspicious) THEN
        RAISE EXCEPTION 'memory %: identity, content and provenance are immutable', OLD.id
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END $$;

-- The exact-duplicate lookup of propose reads proposed rows too; active
-- rows ride memory_active_content_idx.
CREATE INDEX IF NOT EXISTS memory_proposed_content_idx
    ON memory (scope, kind, content_hash) WHERE status = 'proposed';

-- A flag: one review item on one memory. It goes with the memory on purge
-- and on a replay reset (the cascade runs with the owner's rights).
CREATE TABLE IF NOT EXISTS memory_review (
    id               TEXT PRIMARY KEY CHECK (id ~ '^rev_[0-9A-HJKMNP-TV-Z]{26}$'),
    memory_id        TEXT NOT NULL REFERENCES memory (id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    seq              BIGINT NOT NULL CHECK (seq > 0),
    reason           TEXT NOT NULL CHECK (reason IN ('stale', 'wrong', 'duplicate')),
    note             TEXT CHECK (char_length(note) BETWEEN 1 AND 200 AND note !~ '[[:cntrl:]]'),
    project          TEXT CHECK (project ~ '^[a-z0-9][a-z0-9._-]{0,63}$'),
    source_run_id    TEXT CHECK (char_length(source_run_id) BETWEEN 1 AND 128),
    author_principal TEXT NOT NULL CHECK (author_principal ~ '^class:(edge|agent|operator)$'),
    recorded_at      TIMESTAMPTZ NOT NULL,
    status           TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'accepted', 'dismissed')),
    suspicious       BOOLEAN NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS memory_review_memory_idx ON memory_review (memory_id);

-- 0002's default privileges grant UPDATE on every column; a review changes
-- only its status.
REVOKE UPDATE ON memory_review FROM ultron_app;
GRANT SELECT, INSERT ON memory_review TO ultron_app;
GRANT UPDATE (status) ON memory_review TO ultron_app;
GRANT SELECT ON memory_review TO ultron_ro;
