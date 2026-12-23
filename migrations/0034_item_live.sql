-- ULTRON-18: what the executor found on the site of a send, on each item the
-- send carried: the commit it looked for, the result and when it was found. Insert-only, and the newest row of an item is what holds. It is a
-- table beside gate_head and review, not a verb of item_event: a verdict
-- moves no item, and a brain that does not know a verb stops the fold of the
-- whole journal at it (`ultron doctor --items`).
-- A new table and index only: no existing row, column, check or grant changes,
-- so the image before this one runs on.
-- additive: yes
-- Reversal: DROP TABLE item_live; then DELETE FROM schema_migrations WHERE
-- version = 34, or a later deploy skips this file. Only the verdicts are lost:
-- `ultron agent` tells those of the last week again when it starts.
SET LOCAL lock_timeout = '5s';
CREATE TABLE IF NOT EXISTS item_live (
    id      BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    item_id TEXT NOT NULL REFERENCES item (id),
    sha     TEXT NOT NULL CHECK (sha ~ '^[0-9a-f]{40}$'),
    result  TEXT NOT NULL CHECK (result IN ('pass', 'fail', 'never', 'unchecked')),
    at      TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS item_live_item_idx ON item_live (item_id, id DESC);

GRANT SELECT, INSERT ON item_live TO ultron_app;
GRANT SELECT ON item_live TO ultron_ro;
