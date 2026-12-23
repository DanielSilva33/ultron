-- ULTRON-55: an idea. His words sent from the board are an item of the kind
-- idea: `adopt` gives a card made of it its ok, `plan` leaves it waiting for
-- them, and it is done with its last card, so with no landed commit of its own.
-- Every check only widens: each row of before still passes, so the image
-- before this one runs on. It lists an idea, and its `item verify` stops at the first
-- event of one. It drops and adds CHECKs, so it is not marked additive: the
-- operator names it with --allow-migration.
-- Reversal: only while no idea exists: put the checks of 0025 and 0033 back,
-- then DELETE FROM schema_migrations WHERE version = 37.
SET LOCAL lock_timeout = '5s';
ALTER TABLE item_event DROP CONSTRAINT IF EXISTS item_event_op_check;
ALTER TABLE item_event ADD CONSTRAINT item_event_op_check CHECK (op IN ('add', 'propose', 'approve', 'ready',
    'claim', 'review', 'land', 'watch', 'done', 'block', 'unblock', 'drop', 'set', 'git', 'renew', 'expire',
    'grant', 'revoke', 'adopt', 'plan')) NOT VALID;

ALTER TABLE item DROP CONSTRAINT IF EXISTS item_kind_check;
ALTER TABLE item ADD CONSTRAINT item_kind_check CHECK (kind IN ('task', 'epic', 'idea')) NOT VALID;

-- The two unnamed table checks of 0025, found by what they say.
DO $$
DECLARE c TEXT;
BEGIN
    FOR c IN SELECT conname FROM pg_constraint WHERE conrelid = 'item'::regclass AND contype = 'c'
        AND conname NOT IN ('item_done_landed', 'item_kind_state', 'item_worked')
        AND (pg_get_constraintdef(oid) LIKE '%landed_sha IS NOT NULL%'
          OR pg_get_constraintdef(oid) LIKE '%kind = ''task''%')
    LOOP EXECUTE format('ALTER TABLE item DROP CONSTRAINT %I', c); END LOOP;
END $$;
ALTER TABLE item DROP CONSTRAINT IF EXISTS item_done_landed;
ALTER TABLE item ADD CONSTRAINT item_done_landed CHECK (state <> 'done' OR landed_sha IS NOT NULL OR kind = 'idea') NOT VALID;
ALTER TABLE item DROP CONSTRAINT IF EXISTS item_kind_state;
ALTER TABLE item ADD CONSTRAINT item_kind_state CHECK (kind = 'task' OR state IN ('proposed', 'backlog', 'dropped')
    OR kind = 'idea' AND state IN ('ready', 'running', 'blocked', 'watching', 'done')) NOT VALID;
ALTER TABLE item DROP CONSTRAINT IF EXISTS item_worked;
ALTER TABLE item ADD CONSTRAINT item_worked CHECK (state IN ('proposed', 'backlog', 'blocked', 'dropped')
    OR approved_at IS NOT NULL AND (goal <> '' AND accept <> '' AND class IS NOT NULL AND cardinality(checks) > 0
        OR kind = 'idea' AND context <> '')) NOT VALID;
