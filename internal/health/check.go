package health

import "github.com/xalevagre7/riftapi/internal/domain"

// IsHealthy reports whether the latest Sync Attempt succeeded and the
// published Gallery Snapshot meets the configured card-count threshold.
// Snapshot and attempt remain separate so a failed attempt cannot make the
// prior published Snapshot disappear from health output.
func IsHealthy(snapshot *domain.Snapshot, attempt *domain.SyncAttempt, minCardCount int) bool {
	return snapshot != nil && snapshot.CardCount != nil &&
		attempt != nil && attempt.Status == domain.SyncStatusOK &&
		*snapshot.CardCount >= minCardCount
}
