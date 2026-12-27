package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/xalevagre7/riftapi/internal/domain"
)

// SnapshotMetadata contains the upstream metadata that accompanies a
// successful Gallery Snapshot publication. The committed Card count and
// publication time are derived inside the transaction, so they cannot
// disagree with the rows that are stored.
type SnapshotMetadata struct {
	BuildID string
}

// SnapshotDiff summarizes the Riftbound IDs added, updated, and removed by a
// committed Gallery Snapshot publication.
type SnapshotDiff struct {
	Added   []string
	Updated []string
	Removed []string
}

// Changed reports whether the publication added, updated, or removed any card.
func (d SnapshotDiff) Changed() bool {
	return len(d.Added) > 0 || len(d.Updated) > 0 || len(d.Removed) > 0
}

// Summary formats a compact one-line diff summary suitable for logs and alerts.
func (d SnapshotDiff) Summary() string {
	if !d.Changed() {
		return "no card changes"
	}
	parts := []string{fmt.Sprintf("+%d added, ~%d updated, -%d removed", len(d.Added), len(d.Updated), len(d.Removed))}
	if s := sampleIDs("added", d.Added, 10); s != "" {
		parts = append(parts, s)
	}
	if s := sampleIDs("updated", d.Updated, 10); s != "" {
		parts = append(parts, s)
	}
	if s := sampleIDs("removed", d.Removed, 10); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

func sampleIDs(label string, ids []string, limit int) string {
	if len(ids) == 0 {
		return ""
	}
	if len(ids) <= limit {
		return fmt.Sprintf("%s: %s", label, strings.Join(ids, ", "))
	}
	return fmt.Sprintf("%s: %s (+%d more)", label, strings.Join(ids[:limit], ", "), len(ids)-limit)
}

const cardUpsertSQL = `
	INSERT INTO cards (riftbound_id, public_code, set_id, collector_number, name, clean_name, payload, first_seen_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(riftbound_id) DO UPDATE SET
		public_code      = excluded.public_code,
		set_id           = excluded.set_id,
		collector_number = excluded.collector_number,
		name             = excluded.name,
		clean_name       = excluded.clean_name,
		payload          = excluded.payload,
		first_seen_at    = cards.first_seen_at,
		updated_at       = CASE
			WHEN ? = 1 THEN excluded.updated_at
			ELSE cards.updated_at
		END
`

const setUpsertSQL = `
	INSERT INTO sets (set_id, card_count, payload)
	VALUES (?, ?, ?)
	ON CONFLICT(set_id) DO UPDATE SET
		card_count = excluded.card_count,
		payload    = excluded.payload
`

func execCardUpsert(ctx context.Context, execer sqlExecer, row CardRow, firstSeen sql.NullString, nowUTC string, modified bool) (sql.Result, error) {
	changedFlag := 0
	if modified {
		changedFlag = 1
	}
	args := append(cardArgs(row), firstSeen, nowUTC, changedFlag)
	return execer.ExecContext(ctx, cardUpsertSQL, args...)
}

func execSetUpsert(ctx context.Context, execer sqlExecer, row SetRow) (sql.Result, error) {
	return execer.ExecContext(ctx, setUpsertSQL, row.SetID, row.CardCount, row.Payload)
}

func computeCardDiff(ctx context.Context, tx *sql.Tx, rows []CardRow) (SnapshotDiff, error) {
	existing := make(map[string][]byte)
	qrows, err := tx.QueryContext(ctx, `SELECT riftbound_id, payload FROM cards`)
	if err != nil {
		return SnapshotDiff{}, fmt.Errorf("read existing cards for diff: %w", err)
	}
	for qrows.Next() {
		var id string
		var payload []byte
		if err := qrows.Scan(&id, &payload); err != nil {
			_ = qrows.Close()
			return SnapshotDiff{}, fmt.Errorf("scan existing card for diff: %w", err)
		}
		existing[id] = payload
	}
	if err := closeRows(qrows); err != nil {
		return SnapshotDiff{}, fmt.Errorf("close existing cards cursor: %w", err)
	}

	var diff SnapshotDiff
	seenNew := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		seenNew[row.RiftboundID] = struct{}{}
		prev, ok := existing[row.RiftboundID]
		switch {
		case !ok:
			diff.Added = append(diff.Added, row.RiftboundID)
		case !bytes.Equal(prev, row.Payload):
			diff.Updated = append(diff.Updated, row.RiftboundID)
		}
	}
	for id := range existing {
		if _, ok := seenNew[id]; !ok {
			diff.Removed = append(diff.Removed, id)
		}
	}
	sort.Strings(diff.Added)
	sort.Strings(diff.Updated)
	sort.Strings(diff.Removed)
	return diff, nil
}

func loadSeenHistory(ctx context.Context, tx *sql.Tx) (map[string]sql.NullString, error) {
	history := make(map[string]sql.NullString)
	qrows, err := tx.QueryContext(ctx, `SELECT riftbound_id, first_seen_at FROM card_seen_history`)
	if err != nil {
		return nil, fmt.Errorf("read card_seen_history: %w", err)
	}
	for qrows.Next() {
		var id string
		var firstSeen sql.NullString
		if err := qrows.Scan(&id, &firstSeen); err != nil {
			_ = qrows.Close()
			return nil, fmt.Errorf("scan card_seen_history: %w", err)
		}
		history[strings.ToLower(strings.TrimSpace(id))] = firstSeen
	}
	if err := closeRows(qrows); err != nil {
		return nil, fmt.Errorf("close card_seen_history cursor: %w", err)
	}
	return history, nil
}

// replaceCards writes the deduplicated card rows and removes rows from older
// snapshots using a temp table so large catalogs never hit SQLite's bind
// parameter limit. card_seen_history retains every Riftbound ID ever published
// so temporarily missing cards restore their original first_seen_at when they
// return instead of reappearing as newly spoiled. Must be called inside a
// transaction.
func replaceCards(ctx context.Context, execer sqlExecer, rows []CardRow, updatedIDs map[string]struct{}, seenHistory map[string]sql.NullString, nowUTC string) error {
	if _, err := execer.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS _snapshot_card_ids (riftbound_id TEXT PRIMARY KEY)`); err != nil {
		return fmt.Errorf("create temp card ids table: %w", err)
	}
	if _, err := execer.ExecContext(ctx, `DELETE FROM _snapshot_card_ids`); err != nil {
		return fmt.Errorf("clear temp card ids table: %w", err)
	}
	for _, row := range rows {
		normID := strings.ToLower(strings.TrimSpace(row.RiftboundID))
		firstSeen, previouslySeen := seenHistory[normID]
		if !previouslySeen {
			firstSeen = sql.NullString{String: nowUTC, Valid: true}
			if _, err := execer.ExecContext(
				ctx,
				`INSERT INTO card_seen_history (riftbound_id, first_seen_at) VALUES (?, ?)`,
				row.RiftboundID, nowUTC,
			); err != nil {
				return fmt.Errorf("record card_seen_history %s: %w", row.RiftboundID, err)
			}
			seenHistory[normID] = firstSeen
		}
		_, modified := updatedIDs[row.RiftboundID]
		if _, err := execCardUpsert(ctx, execer, row, firstSeen, nowUTC, modified); err != nil {
			return fmt.Errorf("upsert card %s: %w", row.RiftboundID, err)
		}
		if _, err := execer.ExecContext(ctx, `INSERT INTO _snapshot_card_ids (riftbound_id) VALUES (?)`, row.RiftboundID); err != nil {
			return fmt.Errorf("stage card id %s: %w", row.RiftboundID, err)
		}
	}
	if _, err := execer.ExecContext(ctx, `DELETE FROM cards WHERE riftbound_id NOT IN (SELECT riftbound_id FROM _snapshot_card_ids)`); err != nil {
		return fmt.Errorf("delete stale cards: %w", err)
	}
	if _, err := execer.ExecContext(ctx, `DELETE FROM _snapshot_card_ids`); err != nil {
		return fmt.Errorf("cleanup temp card ids table: %w", err)
	}
	return nil
}

// replaceSets mirrors replaceCards for the sets table using a temp table.
func replaceSets(ctx context.Context, execer sqlExecer, rows []SetRow) error {
	if _, err := execer.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS _snapshot_set_ids (set_id TEXT PRIMARY KEY)`); err != nil {
		return fmt.Errorf("create temp set ids table: %w", err)
	}
	if _, err := execer.ExecContext(ctx, `DELETE FROM _snapshot_set_ids`); err != nil {
		return fmt.Errorf("clear temp set ids table: %w", err)
	}
	for _, row := range rows {
		if _, err := execSetUpsert(ctx, execer, row); err != nil {
			return fmt.Errorf("upsert set %s: %w", row.SetID, err)
		}
		if _, err := execer.ExecContext(ctx, `INSERT INTO _snapshot_set_ids (set_id) VALUES (?)`, row.SetID); err != nil {
			return fmt.Errorf("stage set id %s: %w", row.SetID, err)
		}
	}
	if _, err := execer.ExecContext(ctx, `DELETE FROM sets WHERE set_id NOT IN (SELECT set_id FROM _snapshot_set_ids)`); err != nil {
		return fmt.Errorf("delete stale sets: %w", err)
	}
	if _, err := execer.ExecContext(ctx, `DELETE FROM _snapshot_set_ids`); err != nil {
		return fmt.Errorf("cleanup temp set ids table: %w", err)
	}
	return nil
}

func rebuildCardsFTS(ctx context.Context, execer sqlExecer) error {
	if _, err := execer.ExecContext(ctx, `DELETE FROM cards_fts`); err != nil {
		return fmt.Errorf("clear cards_fts: %w", err)
	}
	if _, err := execer.ExecContext(ctx, `
		INSERT INTO cards_fts (riftbound_id, name, clean_name, plain_text)
		SELECT
			riftbound_id,
			name,
			clean_name,
			COALESCE(json_extract(payload, '$.text.plain'), '')
		FROM cards
	`); err != nil {
		return fmt.Errorf("populate cards_fts: %w", err)
	}
	return nil
}

// SyncSnapshot atomically publishes a complete Gallery Snapshot. Domain
// Cards and Sets cross this seam; JSON encoding, denormalised row
// construction, FTS5 indexing, and diff calculation stay inside the store.
// A non-empty Card collection with no duplicate Riftbound IDs is required
// before any transaction begins.
//
// Cards, Sets, cards_fts, and successful Snapshot plus Sync Attempt metadata
// are committed together. If any write fails, the transaction is rolled back
// and the previous publication remains readable. Failed runs should call
// MarkSyncFailed separately after this transaction has rolled back.
func (s *Store) SyncSnapshot(ctx context.Context, cards []*domain.Card, sets []*domain.Set, metadata SnapshotMetadata) (SnapshotDiff, error) {
	if s == nil || s.db == nil {
		return SnapshotDiff{}, fmt.Errorf("store is not open")
	}
	cardRows, setRows, err := snapshotRows(cards, sets)
	if err != nil {
		return SnapshotDiff{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SnapshotDiff{}, fmt.Errorf("begin snapshot tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	nowUTC := time.Now().UTC().Format(time.RFC3339)

	diff, err := computeCardDiff(ctx, tx, cardRows)
	if err != nil {
		return SnapshotDiff{}, err
	}
	seenHistory, err := loadSeenHistory(ctx, tx)
	if err != nil {
		return SnapshotDiff{}, err
	}
	updatedIDs := make(map[string]struct{}, len(diff.Updated))
	for _, id := range diff.Updated {
		updatedIDs[id] = struct{}{}
	}
	if err := replaceCards(ctx, tx, cardRows, updatedIDs, seenHistory, nowUTC); err != nil {
		return SnapshotDiff{}, fmt.Errorf("replace cards: %w", err)
	}
	if err := replaceSets(ctx, tx, setRows); err != nil {
		return SnapshotDiff{}, fmt.Errorf("replace sets: %w", err)
	}
	if err := rebuildCardsFTS(ctx, tx); err != nil {
		return SnapshotDiff{}, fmt.Errorf("rebuild fts: %w", err)
	}
	if err := markSnapshotAndAttemptOK(ctx, tx, len(cardRows), metadata.BuildID, nowUTC); err != nil {
		return SnapshotDiff{}, fmt.Errorf("mark snapshot and attempt ok: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return SnapshotDiff{}, fmt.Errorf("commit snapshot: %w", err)
	}
	return diff, nil
}

func markSnapshotAndAttemptOK(ctx context.Context, execer sqlExecer, cardCount int, buildID, nowUTC string) error {
	var publishedBuild sql.NullString
	if buildID != "" {
		publishedBuild = sql.NullString{String: buildID, Valid: true}
	}
	res, err := execer.ExecContext(ctx, `
		UPDATE sync_state
		SET published_at = ?,
		    published_card_count = ?,
		    published_build_id = ?,
		    last_attempt_at = ?,
		    last_attempt_status = ?,
		    last_attempt_error = NULL
		WHERE id = 1
	`, nowUTC, cardCount, publishedBuild, nowUTC, string(domain.SyncStatusOK))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("expected 1 row updated, got %d (state bootstrap row missing?)", n)
	}
	return nil
}

// snapshotRows validates the domain publication and converts it to the
// denormalised rows owned by the SQLite store. It performs no database work,
// so rejected input cannot partially mutate a publication.
func snapshotRows(cards []*domain.Card, sets []*domain.Set) ([]CardRow, []SetRow, error) {
	if len(cards) == 0 {
		return nil, nil, fmt.Errorf("snapshot contains no cards")
	}

	cardRows := make([]CardRow, 0, len(cards))
	seenCards := make(map[string]struct{}, len(cards))
	for i, card := range cards {
		if card == nil {
			return nil, nil, fmt.Errorf("snapshot card %d is nil", i)
		}
		id := strings.ToLower(strings.TrimSpace(card.RiftboundID))
		if id == "" {
			return nil, nil, fmt.Errorf("snapshot card %d has empty Riftbound ID", i)
		}
		if _, exists := seenCards[id]; exists {
			return nil, nil, fmt.Errorf("duplicate Riftbound ID %q in snapshot", card.RiftboundID)
		}
		seenCards[id] = struct{}{}

		payload, err := json.Marshal(card)
		if err != nil {
			return nil, nil, fmt.Errorf("encode card %s: %w", card.RiftboundID, err)
		}
		cardRows = append(cardRows, CardRow{
			RiftboundID:     card.RiftboundID,
			PublicCode:      card.PublicCode,
			SetID:           card.Set.SetID,
			CollectorNumber: card.CollectorNumber,
			Name:            card.Name,
			CleanName:       card.Metadata.CleanName,
			Payload:         payload,
		})
	}

	setRows := make([]SetRow, 0, len(sets))
	seenSets := make(map[string]struct{}, len(sets))
	for i, set := range sets {
		if set == nil {
			return nil, nil, fmt.Errorf("snapshot set %d is nil", i)
		}
		setID := strings.ToLower(strings.TrimSpace(set.SetID))
		if setID == "" {
			return nil, nil, fmt.Errorf("snapshot set %d has empty set ID", i)
		}
		if _, exists := seenSets[setID]; exists {
			return nil, nil, fmt.Errorf("duplicate set ID %q in snapshot", set.SetID)
		}
		seenSets[setID] = struct{}{}

		payload, err := json.Marshal(set)
		if err != nil {
			return nil, nil, fmt.Errorf("encode set %s: %w", set.SetID, err)
		}
		cardCount := 0
		if set.CardCount != nil {
			cardCount = *set.CardCount
		}
		setRows = append(setRows, SetRow{
			SetID:     set.SetID,
			CardCount: cardCount,
			Payload:   payload,
		})
	}
	return cardRows, setRows, nil
}
