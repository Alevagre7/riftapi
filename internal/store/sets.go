package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// SetRow is the database-level representation of a Set. The full Set JSON is
// in Payload; the indexed fields are the primary key (SetID) and the
// denormalised CardCount.
type SetRow struct {
	SetID     string
	CardCount int
	Payload   []byte
}

// ListSetsOptions is the parameter set for ListSets.
type ListSetsOptions struct {
	Page int
	Size int
}

// GetSetByID returns the set with the given set_id (e.g. "ogn") or
// sql.ErrNoRows if no such set exists. The match is case-insensitive.
func (s *Store) GetSetByID(ctx context.Context, setID string) (*SetRow, error) {
	const q = `SELECT set_id, card_count, payload FROM sets WHERE set_id = ? COLLATE NOCASE`
	out := &SetRow{}
	if err := s.db.QueryRowContext(ctx, q, setID).Scan(&out.SetID, &out.CardCount, &out.Payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, sql.ErrNoRows
		}
		return nil, err
	}
	return out, nil
}

// ListSets returns sets with pagination and the total count before pagination.
func (s *Store) ListSets(ctx context.Context, opts ListSetsOptions) ([]*SetRow, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("begin read tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM sets`).Scan(&total); err != nil {
		return nil, 0, err
	}

	_, size, offset := NormalizePagination(opts.Page, opts.Size)

	rows, err := tx.QueryContext(ctx,
		`SELECT set_id, card_count, payload FROM sets ORDER BY set_id LIMIT ? OFFSET ?`,
		size, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	var out []*SetRow
	for rows.Next() {
		row := &SetRow{}
		if err := rows.Scan(&row.SetID, &row.CardCount, &row.Payload); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		out = append(out, row)
	}
	if err := closeRows(rows); err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, fmt.Errorf("commit read tx: %w", err)
	}
	return out, total, nil
}
