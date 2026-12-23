-- ULT-19e: BM25 rescoring of the lexical leg. Each piece's field lengths in
-- tsv_en positions (len_a: title and summary, len_b: heading path, len_d:
-- body), written by the chunk insert; a doc carries its chunks' sums, as it
-- carries their count, so the corpus averages read the doc table only.
-- summary is the frontmatter description, searched at title weight. Rows
-- indexed before this read 0 until the next `ultron index` (the chunker
-- version changed with it).
ALTER TABLE chunk ADD COLUMN IF NOT EXISTS len_a INTEGER NOT NULL DEFAULT 0 CHECK (len_a >= 0);
ALTER TABLE chunk ADD COLUMN IF NOT EXISTS len_b INTEGER NOT NULL DEFAULT 0 CHECK (len_b >= 0);
ALTER TABLE chunk ADD COLUMN IF NOT EXISTS len_d INTEGER NOT NULL DEFAULT 0 CHECK (len_d >= 0);
ALTER TABLE doc ADD COLUMN IF NOT EXISTS len_a BIGINT NOT NULL DEFAULT 0 CHECK (len_a >= 0);
ALTER TABLE doc ADD COLUMN IF NOT EXISTS len_b BIGINT NOT NULL DEFAULT 0 CHECK (len_b >= 0);
ALTER TABLE doc ADD COLUMN IF NOT EXISTS len_d BIGINT NOT NULL DEFAULT 0 CHECK (len_d >= 0);
ALTER TABLE doc ADD COLUMN IF NOT EXISTS summary TEXT NOT NULL DEFAULT '' CHECK (char_length(summary) <= 512);
