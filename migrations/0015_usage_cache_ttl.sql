-- TE-01f: cache_creation_tokens by TTL, from the API's usage.cache_creation.
-- Both NULL on a row shipped without the split (before TE-01f, or a line
-- with none); a re-ship fills them, and like every count they only grow.
ALTER TABLE api_usage
    ADD COLUMN IF NOT EXISTS cache_write_5m_tokens BIGINT CHECK (cache_write_5m_tokens >= 0),
    ADD COLUMN IF NOT EXISTS cache_write_1h_tokens BIGINT CHECK (cache_write_1h_tokens >= 0);

ALTER TABLE api_usage DROP CONSTRAINT IF EXISTS api_usage_cache_ttl_check;
ALTER TABLE api_usage ADD CONSTRAINT api_usage_cache_ttl_check
    CHECK ((cache_write_5m_tokens IS NULL) = (cache_write_1h_tokens IS NULL));
