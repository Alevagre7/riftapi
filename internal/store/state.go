package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xalevagre7/riftapi/internal/domain"
)

// GetHealthState reads published Snapshot metadata and the latest Sync Attempt.
// The two objects are independently nullable: a failed attempt never replaces
// the prior Snapshot, and a fresh database has neither object.
func (s *Store) GetHealthState(ctx context.Context) (*domain.HealthState, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("store is not open")
	}
	const q = `
		SELECT published_at, published_card_count, published_build_id,
		       last_attempt_at, last_attempt_status, last_attempt_error
		FROM sync_state WHERE id = 1
	`
	var (
		publishedAt    any
		publishedCnt   sql.NullInt32
		publishedBuild sql.NullString
		attemptedAt    any
		attemptStatus  sql.NullString
		attemptError   sql.NullString
	)
	if err := s.db.QueryRowContext(ctx, q).Scan(
		&publishedAt, &publishedCnt, &publishedBuild,
		&attemptedAt, &attemptStatus, &attemptError,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("sync state bootstrap row missing: %w", err)
		}
		return nil, err
	}

	pubTime, err := parseSQLiteTime(publishedAt)
	if err != nil {
		return nil, fmt.Errorf("parse published_at: %w", err)
	}
	attTime, err := parseSQLiteTime(attemptedAt)
	if err != nil {
		return nil, fmt.Errorf("parse last_attempt_at: %w", err)
	}

	out := &domain.HealthState{}
	if pubTime != nil || publishedCnt.Valid || publishedBuild.Valid {
		out.Snapshot = &domain.Snapshot{PublishedAt: pubTime}
		if publishedCnt.Valid {
			count := int(publishedCnt.Int32)
			out.Snapshot.CardCount = &count
		}
		if publishedBuild.Valid {
			build := publishedBuild.String
			out.Snapshot.BuildID = &build
		}
	}
	if attTime != nil || attemptStatus.Valid || attemptError.Valid {
		out.LastAttempt = &domain.SyncAttempt{AttemptedAt: attTime}
		if attemptStatus.Valid {
			out.LastAttempt.Status = domain.SyncStatus(attemptStatus.String)
		}
		if attemptError.Valid {
			errText := attemptError.String
			out.LastAttempt.Error = &errText
		}
	}
	return out, nil
}

// MarkSyncFailed records only the latest Sync Attempt using canonical UTC
// RFC3339 format. Published Snapshot metadata is deliberately untouched.
func (s *Store) MarkSyncFailed(ctx context.Context, err error) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("store is not open")
	}
	var attemptError any
	if err != nil {
		attemptError = err.Error()
	}
	attemptedAt := time.Now().UTC().Format(time.RFC3339)
	res, execErr := s.db.ExecContext(ctx, `
		UPDATE sync_state
		SET last_attempt_at = ?, last_attempt_status = ?, last_attempt_error = ?
		WHERE id = 1
	`, attemptedAt, string(domain.SyncStatusFailed), attemptError)
	if execErr != nil {
		return execErr
	}
	n, rowsErr := res.RowsAffected()
	if rowsErr != nil {
		return rowsErr
	}
	if n != 1 {
		return fmt.Errorf("expected 1 row updated, got %d (state bootstrap row missing?)", n)
	}
	return nil
}

// parseSQLiteTime accepts canonical RFC3339 strings, legacy SQLite
// CURRENT_TIMESTAMP strings, or time.Time values returned by modernc.org/sqlite.
func parseSQLiteTime(v any) (*time.Time, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case time.Time:
		u := t.UTC()
		return &u, nil
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return nil, nil
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			time.RFC3339,
			"2006-01-02 15:04:05.999999999-07:00",
			"2006-01-02 15:04:05.999999999Z07:00",
			"2006-01-02 15:04:05",
		} {
			if parsed, err := time.Parse(layout, s); err == nil {
				u := parsed.UTC()
				return &u, nil
			}
		}
		return nil, fmt.Errorf("unrecognized timestamp %q", s)
	case []byte:
		return parseSQLiteTime(string(t))
	default:
		return nil, fmt.Errorf("unexpected timestamp type %T", v)
	}
}
