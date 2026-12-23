-- ULTRON-39: a search also answers from what is written on the items.
-- item.tsv holds the item's own texts; the last answer stays in the journal,
-- with an index on its words. The words are stemmed like a memory's.
-- A turn may also be the final answer of a session the lane opened: role
-- 'worker', with its item. It is no person's word.
-- An answer lists up to 5 titles behind its k lines, so a logged search holds
-- up to k + 5 ids.
-- search_log.aside is what stood beside the results (item ids, the note's id):
-- a get of one of those, class 'item' or 'doc', is no verdict on the ranking.
-- The columns and indexes are new and the CHECKs only widen, so the image
-- before this one runs on. It drops and adds them again, so it is not
-- marked additive: the operator names it with --allow-migration.
-- The undo cuts the logged lists back to k and deletes the workers' answers. The lane's journals still hold them:
-- with $ULTRON_HOME/turns/workers.json removed the next pass sends them again.
-- Reversal, all the lines, or a later deploy skips this file:
-- ALTER TABLE search_log DROP CONSTRAINT search_log_check;
-- UPDATE search_log SET result_ids = result_ids[1:k], result_classes = result_classes[1:k] WHERE cardinality(result_ids) > k;
-- ALTER TABLE search_log ADD CONSTRAINT search_log_check CHECK (cardinality(result_ids) = cardinality(result_classes) AND cardinality(result_ids) <= k);
-- ALTER TABLE search_log DROP COLUMN aside;
-- DELETE FROM get_log WHERE class = 'item';
-- ALTER TABLE get_log DROP CONSTRAINT get_log_class_check;
-- ALTER TABLE get_log ADD CONSTRAINT get_log_class_check CHECK (class IN ('doc', 'memory', 'turn'));
-- DELETE FROM turn WHERE role = 'worker';
-- ALTER TABLE turn DROP CONSTRAINT turn_worker_item, DROP COLUMN item;
-- ALTER TABLE turn DROP CONSTRAINT turn_role_check;
-- ALTER TABLE turn ADD CONSTRAINT turn_role_check CHECK (role IN ('human', 'final', 'handback'));
-- DROP INDEX item_event_answer_idx;
-- DROP INDEX item_tsv_idx;
-- ALTER TABLE item DROP COLUMN tsv;
-- DELETE FROM schema_migrations WHERE version = 35;
SET LOCAL lock_timeout = '5s';
ALTER TABLE item ADD COLUMN IF NOT EXISTS tsv TSVECTOR GENERATED ALWAYS AS (
    setweight(to_tsvector('english'::regconfig, title), 'A') ||
    setweight(to_tsvector('english'::regconfig, goal || E'\n' || accept), 'B') ||
    setweight(to_tsvector('english'::regconfig, context), 'C')) STORED;
CREATE INDEX IF NOT EXISTS item_tsv_idx ON item USING gin (tsv);
CREATE INDEX IF NOT EXISTS item_event_answer_idx ON item_event
    USING gin (to_tsvector('english'::regconfig, data->>'answer')) WHERE op = 'unblock';

ALTER TABLE turn ADD COLUMN IF NOT EXISTS item TEXT;
ALTER TABLE turn DROP CONSTRAINT IF EXISTS turn_role_check;
ALTER TABLE turn ADD CONSTRAINT turn_role_check CHECK (role IN ('human', 'final', 'handback', 'worker'));
ALTER TABLE turn DROP CONSTRAINT IF EXISTS turn_worker_item;
ALTER TABLE turn ADD CONSTRAINT turn_worker_item CHECK ((role = 'worker') = (item IS NOT NULL));

ALTER TABLE search_log DROP CONSTRAINT IF EXISTS search_log_check;
ALTER TABLE search_log ADD CONSTRAINT search_log_check
    CHECK (cardinality(result_ids) = cardinality(result_classes) AND cardinality(result_ids) <= k + 5);
ALTER TABLE search_log ADD COLUMN IF NOT EXISTS aside TEXT[];
ALTER TABLE search_log ALTER COLUMN aside SET STATISTICS 0;
ALTER TABLE get_log DROP CONSTRAINT IF EXISTS get_log_class_check;
ALTER TABLE get_log ADD CONSTRAINT get_log_class_check CHECK (class IN ('doc', 'memory', 'turn', 'item'));
