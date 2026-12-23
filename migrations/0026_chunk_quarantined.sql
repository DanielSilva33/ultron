-- ULT-MA1: a section that reads like an instruction override is indexed as
-- 'quarantined': kept, and left out of default search like 'superseded'.
-- Widens one CHECK; no row changes until the next `ultron index`. 0025 is
-- another item's; the two do not depend on each other.
-- Reversal: UPDATE chunk SET status = 'superseded' WHERE status = 'quarantined';
-- then the two ALTERs below without 'quarantined'.
-- The ALTER locks readers out of chunk, and a pg_dump can hold that off: fail
-- the migration rather than queue every search behind it.
SET LOCAL lock_timeout = '5s';
ALTER TABLE chunk DROP CONSTRAINT IF EXISTS chunk_status_check;
ALTER TABLE chunk ADD CONSTRAINT chunk_status_check
    CHECK (status IN ('active', 'proposed', 'superseded', 'quarantined'));
