-- 005_card_seen_history.sql — persist every Riftbound ID ever seen so
-- temporarily removed cards (e.g. upstream pagination glitches) do not
-- reappear as newly spoiled when they return, and reset pre-existing baseline
-- cards to NULL so historical edits/flaps do not flood first_seen_since.

CREATE TABLE IF NOT EXISTS card_seen_history (
    riftbound_id TEXT PRIMARY KEY COLLATE NOCASE,
    first_seen_at TEXT
);

INSERT OR IGNORE INTO card_seen_history (riftbound_id, first_seen_at)
SELECT riftbound_id, NULL
FROM cards;

UPDATE cards
SET first_seen_at = NULL,
    updated_at = NULL;

CREATE INDEX IF NOT EXISTS idx_cards_first_seen_at ON cards(first_seen_at);
