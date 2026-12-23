-- ULT-21a: search over docs and memories, lexical first.

-- memory.tsv: english stems, title weight A, body D. Generated, so the
-- journal projection fills it without naming it.
ALTER TABLE memory ADD COLUMN IF NOT EXISTS tsv TSVECTOR GENERATED ALWAYS AS (
    setweight(to_tsvector('english'::regconfig, title), 'A')
    || setweight(to_tsvector('english'::regconfig, body), 'D')) STORED;
CREATE INDEX IF NOT EXISTS memory_tsv_idx ON memory USING gin (tsv);

-- Drift state, derived like hits: not journaled, so a replay clears it and
-- the drift job (ULT-22b) sets it again. Nothing writes it yet.
ALTER TABLE memory ADD COLUMN IF NOT EXISTS stale_suspect BOOLEAN NOT NULL DEFAULT false;

-- What a section says about itself in its first lines ("Status: superseded
-- by ..."); a marker in the lead of the file covers every section. Set by
-- the doc upsert, so a file indexed before this stays 'active' until the
-- next `ultron index` (the chunker version changed with it).
ALTER TABLE chunk ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active'
    CHECK (status IN ('active', 'proposed', 'superseded'));
