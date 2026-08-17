package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xalevagre7/riftapi/internal/domain"
)

// sqlExecer is implemented by both *sql.DB and *sql.Tx. Keeping the Store's
// private write helpers on this small interface lets the full-snapshot
// transaction share one SQL implementation.
type sqlExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// SnapshotMetadata contains the upstream metadata that accompanies a
// successful Gallery Snapshot publication. The committed Card count and
// publication time are derived inside the transaction, so they cannot
// disagree with the rows that are stored.
type SnapshotMetadata struct {
	BuildID string
}

const cardUpsertSQL = `
	INSERT INTO cards (riftbound_id, public_code, set_id, collector_number, name, clean_name, payload)
	VALUES (?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(riftbound_id) DO UPDATE SET
		public_code      = excluded.public_code,
		set_id           = excluded.set_id,
		collector_number = excluded.collector_number,
		name             = excluded.name,
		clean_name       = excluded.clean_name,
		payload          = excluded.payload,
		updated_at       = CURRENT_TIMESTAMP
`

const setUpsertSQL = `
	INSERT INTO sets (set_id, card_count, payload)
	VALUES (?, ?, ?)
	ON CONFLICT(set_id) DO UPDATE SET
		card_count = excluded.card_count,
		payload    = excluded.payload
`

func execCardUpsert(ctx context.Context, execer sqlExecer, row CardRow) (sql.Result, error) {
	return execer.ExecContext(ctx, cardUpsertSQL, cardArgs(row)...)
}

func execSetUpsert(ctx context.Context, execer sqlExecer, row SetRow) (sql.Result, error) {
	return execer.ExecContext(ctx, setUpsertSQL, row.SetID, row.CardCount, row.Payload)
}

// replaceCards writes the supplied card set and removes rows from older
// snapshots that are not in it. It must be called inside a transaction when
// callers need the replacement to be atomic.
func replaceCards(ctx context.Context, execer sqlExecer, rows []CardRow) error {
	ids := make([]string, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if _, ok := seen[row.RiftboundID]; ok {
			continue
		}
		seen[row.RiftboundID] = struct{}{}
		ids = append(ids, row.RiftboundID)
		if _, err := execCardUpsert(ctx, execer, row); err != nil {
			return fmt.Errorf("upsert card %s: %w", row.RiftboundID, err)
		}
	}

	if len(ids) == 0 {
		if _, err := execer.ExecContext(ctx, "DELETE FROM cards"); err != nil {
			return fmt.Errorf("delete cards: %w", err)
		}
		return nil
	}

	placeholders := strings.Repeat("?,", len(ids))
	placeholders = strings.TrimSuffix(placeholders, ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	if _, err := execer.ExecContext(ctx,
		"DELETE FROM cards WHERE riftbound_id NOT IN ("+placeholders+")", args...,
	); err != nil {
		return fmt.Errorf("delete stale cards: %w", err)
	}
	return nil
}

// replaceSets mirrors replaceCards for the sets table. Keeping this in the
// same snapshot transaction prevents removed sets from lingering after a
// successful sync.
func replaceSets(ctx context.Context, execer sqlExecer, rows []SetRow) error {
	ids := make([]string, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if _, ok := seen[row.SetID]; ok {
			continue
		}
		seen[row.SetID] = struct{}{}
		ids = append(ids, row.SetID)
		if _, err := execSetUpsert(ctx, execer, row); err != nil {
			return fmt.Errorf("upsert set %s: %w", row.SetID, err)
		}
	}

	if len(ids) == 0 {
		if _, err := execer.ExecContext(ctx, "DELETE FROM sets"); err != nil {
			return fmt.Errorf("delete sets: %w", err)
		}
		return nil
	}

	placeholders := strings.Repeat("?,", len(ids))
	placeholders = strings.TrimSuffix(placeholders, ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	if _, err := execer.ExecContext(ctx,
		"DELETE FROM sets WHERE set_id NOT IN ("+placeholders+")", args...,
	); err != nil {
		return fmt.Errorf("delete stale sets: %w", err)
	}
	return nil
}

// SyncSnapshot atomically publishes a complete Gallery Snapshot. Domain
// Cards and Sets cross this seam; JSON encoding and denormalised row
// construction stay inside the store. A non-empty Card collection with no
// duplicate Riftbound IDs is required before any transaction begins.
//
// Cards, Sets, and successful Snapshot plus Sync Attempt metadata are
// committed together. If any write fails, the transaction is rolled back and
// the previous publication remains readable. Failed runs should call
// State().MarkFailed separately, after this transaction has rolled back.
func (s *Store) SyncSnapshot(ctx context.Context, cards []*domain.Card, sets []*domain.Set, metadata SnapshotMetadata) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("store is not open")
	}
	cardRows, setRows, err := snapshotRows(cards, sets)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin snapshot tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := replaceCards(ctx, tx, cardRows); err != nil {
		return fmt.Errorf("replace cards: %w", err)
	}
	if err := replaceSets(ctx, tx, setRows); err != nil {
		return fmt.Errorf("replace sets: %w", err)
	}
	if err := markSnapshotAndAttemptOK(ctx, tx, len(cardRows), metadata.BuildID); err != nil {
		return fmt.Errorf("mark snapshot and attempt ok: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit snapshot: %w", err)
	}
	return nil
}

func markSnapshotAndAttemptOK(ctx context.Context, execer sqlExecer, cardCount int, buildID string) error {
	var publishedBuild sql.NullString
	if buildID != "" {
		publishedBuild = sql.NullString{String: buildID, Valid: true}
	}
	res, err := execer.ExecContext(ctx, `
		UPDATE sync_state
		SET published_at = CURRENT_TIMESTAMP,
		    published_card_count = ?,
		    published_build_id = ?,
		    last_attempt_at = CURRENT_TIMESTAMP,
		    last_attempt_status = ?,
		    last_attempt_error = NULL
		WHERE id = 1
	`, cardCount, publishedBuild, string(domain.SyncStatusOK))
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
	for i, set := range sets {
		if set == nil {
			return nil, nil, fmt.Errorf("snapshot set %d is nil", i)
		}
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
