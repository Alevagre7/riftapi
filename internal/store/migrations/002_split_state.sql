-- 002_split_state.sql — separate published Snapshot from latest Sync Attempt.
--
-- The 001 schema called every value “last sync” even though successful
-- values identified the published Gallery Snapshot and failed values only
-- described an attempted publication. Rebuild the singleton table so the
-- old columns disappear after this migration.

CREATE TABLE sync_state_split (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    published_at TIMESTAMP,
    published_card_count INTEGER,
    published_build_id TEXT,
    last_attempt_at TIMESTAMP,
    last_attempt_status TEXT,
    last_attempt_error TEXT
);

INSERT INTO sync_state_split (
    id,
    published_at,
    published_card_count,
    published_build_id,
    last_attempt_at,
    last_attempt_status,
    last_attempt_error
)
SELECT
    id,
    CASE WHEN last_status = 'ok' THEN last_sync_at ELSE NULL END,
    CASE
        WHEN last_status = 'ok' THEN last_card_count
        WHEN last_status = 'failed' THEN (SELECT COUNT(1) FROM cards)
        ELSE NULL
    END,
    CASE WHEN last_status = 'ok' THEN last_build_id ELSE NULL END,
    last_sync_at,
    last_status,
    CASE WHEN last_status = 'ok' THEN NULL ELSE last_error END
FROM sync_state;

DROP TABLE sync_state;
ALTER TABLE sync_state_split RENAME TO sync_state;
