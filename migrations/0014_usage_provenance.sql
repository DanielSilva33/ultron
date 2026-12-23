-- TE-01b: provenance of a row's ctx. ctx_resolved_pm is the per mille of the
-- chain's computed hashes that resolved; harness_version is the transcript's
-- harness. A partial hash drift in one harness resolves 20-66% and stays
-- chain, so `ultron usage reset-ctx --harness V` finds its rows by version.
-- NULL on rows shipped before TE-01b.
ALTER TABLE api_usage
    ADD COLUMN IF NOT EXISTS ctx_resolved_pm SMALLINT CHECK (ctx_resolved_pm BETWEEN 0 AND 1000),
    ADD COLUMN IF NOT EXISTS harness_version TEXT
        CHECK (char_length(harness_version) <= 32 AND harness_version ~ '^[0-9A-Za-z.+-]+$');

-- A share only on a chain row (IS NOT DISTINCT FROM: a NULL method must
-- fail the check, not pass it). Its own constraint: 0012's checksum is fixed.
ALTER TABLE api_usage DROP CONSTRAINT IF EXISTS api_usage_ctx_provenance_check;
ALTER TABLE api_usage ADD CONSTRAINT api_usage_ctx_provenance_check
    CHECK (ctx_resolved_pm IS NULL OR ctx_method IS NOT DISTINCT FROM 'chain');

-- No index on harness_version: reset-ctx is a rare operator verb, a scan is fine.
