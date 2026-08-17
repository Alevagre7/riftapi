package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/xalevagre7/riftapi/internal/domain"
)

// StateRepo owns the singleton persisted publication and attempt metadata.
// The schema enforces id=1, so there is no key parameter on these methods.
type StateRepo struct{ db *sql.DB }

// NewStateRepo returns a StateRepo backed by db.
func NewStateRepo(db *sql.DB) *StateRepo { return &StateRepo{db: db} }

// Get reads published Snapshot metadata and the latest Sync Attempt. The two
// objects are independently nullable: a failed attempt never replaces the
// prior Snapshot, and a fresh database has neither object.
func (r *StateRepo) Get(ctx context.Context) (*domain.HealthState, error) {
	return getHealthState(ctx, r.db)
}

func getHealthState(ctx context.Context, queryer sqlQueryer) (*domain.HealthState, error) {
	const q = `
		SELECT published_at, published_card_count, published_build_id,
		       last_attempt_at, last_attempt_status, last_attempt_error
		FROM sync_state WHERE id = 1
	`
	var (
		publishedAt    sql.NullTime
		publishedCnt   sql.NullInt32
		publishedBuild sql.NullString
		attemptedAt    sql.NullTime
		attemptStatus  sql.NullString
		attemptError   sql.NullString
	)
	if err := queryer.QueryRowContext(ctx, q).Scan(
		&publishedAt, &publishedCnt, &publishedBuild,
		&attemptedAt, &attemptStatus, &attemptError,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("sync state bootstrap row missing: %w", err)
		}
		return nil, err
	}

	out := &domain.HealthState{}
	if publishedAt.Valid || publishedCnt.Valid || publishedBuild.Valid {
		out.Snapshot = &domain.Snapshot{}
		if publishedAt.Valid {
			t := publishedAt.Time
			out.Snapshot.PublishedAt = &t
		}
		if publishedCnt.Valid {
			count := int(publishedCnt.Int32)
			out.Snapshot.CardCount = &count
		}
		if publishedBuild.Valid {
			build := publishedBuild.String
			out.Snapshot.BuildID = &build
		}
	}
	if attemptedAt.Valid || attemptStatus.Valid || attemptError.Valid {
		out.LastAttempt = &domain.SyncAttempt{}
		if attemptedAt.Valid {
			t := attemptedAt.Time
			out.LastAttempt.AttemptedAt = &t
		}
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

// MarkFailed records only the latest Sync Attempt. Published Snapshot
// metadata is deliberately absent from this UPDATE and therefore unchanged.
func (r *StateRepo) MarkFailed(ctx context.Context, err error) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("state repository is not open")
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	var attemptError any
	if err != nil {
		attemptError = msg
	}
	var attemptedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
	res, execErr := r.db.ExecContext(ctx, `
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
