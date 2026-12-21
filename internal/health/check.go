package health

import (
	"net/http"

	"github.com/xalevagre7/riftapi/internal/domain"
)

// Status is the tri-state verdict reported by GET /health.
type Status string

const (
	// StatusOK means the latest Sync Attempt succeeded and the published
	// Gallery Snapshot meets the configured minimum Card count.
	StatusOK Status = "ok"
	// StatusDegraded means the store is readable, but no valid publication
	// meeting the threshold has been committed yet.
	StatusDegraded Status = "degraded"
	// StatusError means the latest Sync Attempt failed or has an unknown status.
	StatusError Status = "error"
)

// Verdict combines the HTTP status and response flags derived from HealthState.
type Verdict struct {
	Status     Status `json:"status"`
	HTTPStatus int    `json:"-"`
	Degraded   bool   `json:"degraded"`
}

// Checker evaluates a HealthState into a tri-state health Verdict.
type Checker interface {
	Evaluate(state *domain.HealthState) Verdict
}

// ThresholdChecker evaluates health against a minimum published Card count.
type ThresholdChecker struct {
	MinCardCount int
}

// NewThresholdChecker constructs a Checker with a non-negative card-count threshold.
func NewThresholdChecker(minCardCount int) ThresholdChecker {
	if minCardCount < 0 {
		minCardCount = 0
	}
	return ThresholdChecker{MinCardCount: minCardCount}
}

// Evaluate computes the tri-state Verdict for state. A failed latest Sync
// Attempt is always error/503 even when a prior published Snapshot remains
// readable.
func (c ThresholdChecker) Evaluate(state *domain.HealthState) Verdict {
	if state == nil {
		return Verdict{Status: StatusDegraded, HTTPStatus: http.StatusOK, Degraded: true}
	}
	if state.LastAttempt != nil {
		switch state.LastAttempt.Status {
		case domain.SyncStatusFailed:
			return Verdict{Status: StatusError, HTTPStatus: http.StatusServiceUnavailable, Degraded: false}
		case "", domain.SyncStatusOK:
		default:
			return Verdict{Status: StatusError, HTTPStatus: http.StatusServiceUnavailable, Degraded: false}
		}
	}
	if isHealthy(state.Snapshot, state.LastAttempt, c.MinCardCount) {
		return Verdict{Status: StatusOK, HTTPStatus: http.StatusOK, Degraded: false}
	}
	return Verdict{Status: StatusDegraded, HTTPStatus: http.StatusOK, Degraded: true}
}

// IsHealthy reports whether the latest Sync Attempt succeeded and the
// published Gallery Snapshot meets the configured card-count threshold.
func IsHealthy(snapshot *domain.Snapshot, attempt *domain.SyncAttempt, minCardCount int) bool {
	return NewThresholdChecker(minCardCount).Evaluate(&domain.HealthState{
		Snapshot:    snapshot,
		LastAttempt: attempt,
	}).Status == StatusOK
}

func isHealthy(snapshot *domain.Snapshot, attempt *domain.SyncAttempt, minCardCount int) bool {
	return snapshot != nil && snapshot.CardCount != nil &&
		attempt != nil && attempt.Status == domain.SyncStatusOK &&
		*snapshot.CardCount >= minCardCount
}
