-- ULT-22b2a: an imported memory is origin 'import', whatever its export file
-- says. The origin the file named is kept here as a display field: a claim,
-- never read for authority. Journaled, so a replay rebuilds it, and
-- immutable like the rest of the provenance.
-- Reversal: restore memory_immutable() from 0022, then DROP COLUMN.
ALTER TABLE memory ADD COLUMN IF NOT EXISTS claimed_origin TEXT
    CHECK (claimed_origin IN ('operator', 'orchestrator', 'agent', 'harvester'));
ALTER TABLE memory DROP CONSTRAINT IF EXISTS memory_claimed_origin_import;
ALTER TABLE memory ADD CONSTRAINT memory_claimed_origin_import
    CHECK (claimed_origin IS NULL OR origin = 'import');

CREATE OR REPLACE FUNCTION memory_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.id, NEW.kind, NEW.scope, NEW.title, NEW.body, NEW.lang, NEW.content_hash, NEW.origin,
        NEW.attested, NEW.author_principal, NEW.source_run_id, NEW.source_item, NEW.source_ref,
        NEW.evidence, NEW.recorded_at, NEW.valid_from, NEW.suspicious, NEW.claimed_origin)
       IS DISTINCT FROM
       (OLD.id, OLD.kind, OLD.scope, OLD.title, OLD.body, OLD.lang, OLD.content_hash, OLD.origin,
        OLD.attested, OLD.author_principal, OLD.source_run_id, OLD.source_item, OLD.source_ref,
        OLD.evidence, OLD.recorded_at, OLD.valid_from, OLD.suspicious, OLD.claimed_origin) THEN
        RAISE EXCEPTION 'memory %: identity, content and provenance are immutable', OLD.id
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN NEW;
END $$;
