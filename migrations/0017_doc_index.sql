-- ULT-19a: the doc index. A doc is one curated markdown file (files stay
-- truth, every row here is rebuildable); its chunks are the heading sections
-- of internal/mdchunk, so anchors match the eval corpus.
CREATE TABLE IF NOT EXISTS doc (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    path         TEXT NOT NULL UNIQUE
        CHECK (char_length(path) BETWEEN 1 AND 512 AND path !~ '[#[:cntrl:]]'),
    scope        TEXT NOT NULL
        CHECK (scope ~ '^((project|shared):[a-z0-9][a-z0-9._-]{0,63}|global)$'),
    title        TEXT NOT NULL CHECK (char_length(title) <= 200),
    content_hash BYTEA NOT NULL CHECK (octet_length(content_hash) = 32),
    git_sha      TEXT CHECK (git_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$'),
    chunks       INTEGER NOT NULL CHECK (chunks >= 0),
    indexed_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- tsv_en: english stems, doc title weight A, heading path B, body D.
-- tsv_ident: the Go identifier tokens via array_to_tsvector, which skips the
-- parser (it splits CF-123). Both are written by the one upsert statement.
CREATE TABLE IF NOT EXISTS chunk (
    id        BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    doc_id    BIGINT NOT NULL REFERENCES doc (id) ON DELETE CASCADE,
    ord       INTEGER NOT NULL CHECK (ord >= 0),
    slug      TEXT CHECK (char_length(slug) <= 512),
    heading   TEXT NOT NULL CHECK (char_length(heading) <= 1024),
    body      TEXT NOT NULL CHECK (octet_length(body) <= 65536),
    tokens    INTEGER NOT NULL CHECK (tokens >= 0),
    tsv_en    TSVECTOR NOT NULL,
    tsv_ident TSVECTOR NOT NULL,
    UNIQUE (doc_id, ord),
    UNIQUE (doc_id, slug)
);
CREATE INDEX IF NOT EXISTS chunk_tsv_en_idx ON chunk USING gin (tsv_en);
CREATE INDEX IF NOT EXISTS chunk_tsv_ident_idx ON chunk USING gin (tsv_ident);

-- Vectors live beside the chunk, not in it: 1.5 KB of halfvec per row would
-- go to TOAST and slow every FTS scan. Exact scan, no ANN index until a
-- measured p95 asks for one (13-p4 §3.2). Empty until ULT-20.
CREATE TABLE IF NOT EXISTS chunk_embedding (
    chunk_id BIGINT NOT NULL REFERENCES chunk (id) ON DELETE CASCADE,
    model    TEXT NOT NULL CHECK (char_length(model) BETWEEN 1 AND 128),
    dim      INTEGER NOT NULL CHECK (dim BETWEEN 1 AND 4000),
    v        HALFVEC NOT NULL CHECK (vector_dims(v) = dim),
    PRIMARY KEY (chunk_id, model)
);

-- Chunks holding each lexeme, per vector; kept in step by the upsert, in the
-- same transaction. Lexemes in > 20% of chunks drop out of an OR query.
CREATE TABLE IF NOT EXISTS lexeme_stat (
    field  TEXT NOT NULL CHECK (field IN ('en', 'ident')),
    lexeme TEXT NOT NULL,
    ndoc   INTEGER NOT NULL CHECK (ndoc > 0),
    PRIMARY KEY (field, lexeme)
);

-- DELETE only where the upsert needs it: replaced chunks and emptied stats.
-- The embedding cascade runs with the owner's rights, not ultron_app's.
GRANT SELECT, INSERT, UPDATE ON doc, chunk, chunk_embedding, lexeme_stat TO ultron_app;
GRANT DELETE ON chunk, lexeme_stat TO ultron_app;
GRANT SELECT ON doc, chunk, chunk_embedding, lexeme_stat TO ultron_ro;
