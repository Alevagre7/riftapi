-- 001_init.sql — initial schema for riftapi.
--
-- This migration is retained as the historical starting point for existing
-- databases. Migration 002 rebuilds its legacy sync_state columns into the
-- published Snapshot/latest Sync Attempt model before the store is used.
--
-- cards       — one row per Card. The full Card JSON is stored in payload;
--               indexed columns are denormalised for API lookups.
-- sets        — one row per Set with its full JSON payload.
-- sync_state  — the legacy singleton shape consumed only by migration 002.

CREATE TABLE IF NOT EXISTS cards (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    riftbound_id TEXT UNIQUE NOT NULL,
    public_code TEXT,
    set_id TEXT NOT NULL,
    collector_number INTEGER NOT NULL,
    name TEXT NOT NULL,
    clean_name TEXT NOT NULL DEFAULT '',
    payload JSON NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_cards_name       ON cards(name       COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_cards_clean_name ON cards(clean_name COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_cards_set        ON cards(set_id, collector_number);

CREATE TABLE IF NOT EXISTS sets (
    set_id TEXT PRIMARY KEY,
    card_count INTEGER NOT NULL,
    payload JSON NOT NULL
);

CREATE TABLE IF NOT EXISTS sync_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    last_sync_at TIMESTAMP,
    last_status TEXT,
    last_card_count INTEGER,
    last_build_id TEXT,
    last_error TEXT
);

-- Bootstrap the singleton sync_state row.
INSERT OR IGNORE INTO sync_state (id) VALUES (1);
