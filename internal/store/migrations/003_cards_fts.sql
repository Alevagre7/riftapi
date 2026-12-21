-- 003_cards_fts.sql — FTS5 virtual table for ranked card search.
--
-- Stores name, clean_name, and rules text (text.plain) keyed by
-- riftbound_id (UNINDEXED). Backfills from any existing cards rows so
-- live databases upgrade cleanly in place. Store.SyncSnapshot rebuilds
-- cards_fts atomically inside each snapshot publication transaction.

CREATE VIRTUAL TABLE IF NOT EXISTS cards_fts USING fts5(
    riftbound_id UNINDEXED,
    name,
    clean_name,
    plain_text,
    tokenize = 'unicode61 remove_diacritics 2'
);

DELETE FROM cards_fts;

INSERT INTO cards_fts (riftbound_id, name, clean_name, plain_text)
SELECT
    riftbound_id,
    name,
    clean_name,
    COALESCE(json_extract(payload, '$.text.plain'), '')
FROM cards;
