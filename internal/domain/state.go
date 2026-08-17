package domain

import "time"

// SyncStatus is the outcome of the latest Sync Attempt.
type SyncStatus string

const (
	// SyncStatusOK means the latest Sync Attempt published a valid Snapshot.
	SyncStatusOK SyncStatus = "ok"
	// SyncStatusFailed means the latest Sync Attempt failed and the previous
	// Snapshot, if any, remains in place.
	SyncStatusFailed SyncStatus = "failed"
)

// Snapshot is metadata for the published Gallery Snapshot. A nil Snapshot
// means no publication has ever been committed. Individual fields may be nil
// when an older database did not retain that fact.
type Snapshot struct {
	PublishedAt *time.Time `json:"published_at"`
	CardCount   *int       `json:"card_count"`
	BuildID     *string    `json:"build_id"`
}

// SyncAttempt is metadata for the latest Sync Attempt. There is no attempt
// history in the persisted state; logs and alerts retain that history.
type SyncAttempt struct {
	AttemptedAt *time.Time `json:"attempted_at"`
	Status      SyncStatus `json:"status"`
	Error       *string    `json:"error"`
}

// HealthState is the singleton state read by health checks. Snapshot and
// LastAttempt are independently nullable.
type HealthState struct {
	Snapshot    *Snapshot    `json:"snapshot"`
	LastAttempt *SyncAttempt `json:"last_attempt"`
}
