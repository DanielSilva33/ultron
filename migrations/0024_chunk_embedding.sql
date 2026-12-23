-- ULT-21b: the stored vector leg fills chunk_embedding (0017). The brain
-- drops the vectors of a model it no longer runs, so ultron_app may delete
-- them; vectors of a changed or removed chunk already go by the cascade.
-- Rows are derived data: `ultron-brain` re-embeds whatever is missing.
-- Reversal: REVOKE DELETE ON chunk_embedding FROM ultron_app;
GRANT DELETE ON chunk_embedding TO ultron_app;
