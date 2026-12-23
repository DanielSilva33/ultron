-- ULT-19b: a heading section over 380 tokens is stored as several parts
-- under one anchor, each with the contextual header an embedding model
-- reads before its body.
ALTER TABLE chunk ADD COLUMN IF NOT EXISTS part INTEGER NOT NULL DEFAULT 0 CHECK (part >= 0);
ALTER TABLE chunk ADD COLUMN IF NOT EXISTS header TEXT NOT NULL DEFAULT '' CHECK (octet_length(header) <= 512);
CREATE UNIQUE INDEX IF NOT EXISTS chunk_doc_slug_part_key ON chunk (doc_id, slug, part) NULLS NOT DISTINCT;
ALTER TABLE chunk DROP CONSTRAINT IF EXISTS chunk_doc_id_slug_key;
