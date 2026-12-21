-- 004_cards_timestamps.sql — track nullable RFC3339 first_seen_at and updated_at on cards.
--
-- Migration 001 defined updated_at as NOT NULL DEFAULT CURRENT_TIMESTAMP
-- (non-RFC3339 SQLite format updated unconditionally on every sync). Rebuild
-- the cards table so both first_seen_at and updated_at are nullable TEXT
-- columns holding canonical UTC RFC3339 timestamps. Pre-migration rows are
-- intentionally reset to NULL so existing cards do not falsely flood
-- updated_since queries.

CREATE TABLE cards_timestamps (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    riftbound_id TEXT UNIQUE NOT NULL,
    public_code TEXT,
    set_id TEXT NOT NULL,
    collector_number INTEGER NOT NULL,
    name TEXT NOT NULL,
    clean_name TEXT NOT NULL DEFAULT '',
    payload JSON NOT NULL,
    first_seen_at TEXT,
    updated_at TEXT
);

INSERT INTO cards_timestamps (
    id,
    riftbound_id,
    public_code,
    set_id,
    collector_number,
    name,
    clean_name,
    payload,
    first_seen_at,
    updated_at
)
SELECT
    id,
    riftbound_id,
    public_code,
    set_id,
    collector_number,
    name,
    clean_name,
    payload,
    NULL,
    NULL
FROM cards;

DROP TABLE cards;
ALTER TABLE cards_timestamps RENAME TO cards;

CREATE INDEX IF NOT EXISTS idx_cards_name       ON cards(name       COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_cards_clean_name ON cards(clean_name COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_cards_set        ON cards(set_id, collector_number);
CREATE INDEX IF NOT EXISTS idx_cards_updated_at ON cards(updated_at);
