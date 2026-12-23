-- ULT-X0b: the operator's ok for the lane, one per item and with an end. Two
-- journal verbs, both the operator's: grant (sets lane_until and lane_by) and
-- revoke (clears them). Under a live one the brain takes an approving verdict
-- from the edge token. Two nullable columns and a wider CHECK: the image
-- before this one keeps reading and writing. It drops and adds a CHECK, so it
-- is not marked additive: the operator names it with --allow-migration.
-- Reversal: ALTER TABLE item DROP COLUMN lane_until, DROP COLUMN lane_by; the
-- wider CHECK stays (the journal is append-only and may hold both verbs); then
-- DELETE FROM schema_migrations WHERE version = 33, or a later deploy skips
-- this file. The image before this one does not know the verbs: while it runs,
-- `ultron doctor --items` stops at the first grant. Applying the file again
-- leaves both columns empty: revoke, then grant again. Whoever applies 0031
-- again applies this one after it, since 0031 writes the narrower CHECK.
SET LOCAL lock_timeout = '5s';
ALTER TABLE item ADD COLUMN IF NOT EXISTS lane_until TIMESTAMPTZ;
ALTER TABLE item ADD COLUMN IF NOT EXISTS lane_by TEXT;
ALTER TABLE item_event DROP CONSTRAINT IF EXISTS item_event_op_check;
ALTER TABLE item_event ADD CONSTRAINT item_event_op_check CHECK (op IN ('add', 'propose', 'approve', 'ready',
    'claim', 'review', 'land', 'watch', 'done', 'block', 'unblock', 'drop', 'set', 'git', 'renew', 'expire',
    'grant', 'revoke'));
