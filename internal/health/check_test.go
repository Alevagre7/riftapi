package health_test

import (
	"net/http"
	"testing"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/health"
)

func TestThresholdChecker_Evaluate(t *testing.T) {
	count := func(n int) *int { return &n }
	tests := []struct {
		name       string
		state      *domain.HealthState
		minimum    int
		wantStatus health.Status
		wantHTTP   int
		wantDeg    bool
	}{
		{
			name:       "nil state",
			state:      nil,
			minimum:    1,
			wantStatus: health.StatusDegraded,
			wantHTTP:   http.StatusOK,
			wantDeg:    true,
		},
		{
			name:       "empty state",
			state:      &domain.HealthState{},
			minimum:    1,
			wantStatus: health.StatusDegraded,
			wantHTTP:   http.StatusOK,
			wantDeg:    true,
		},
		{
			name: "nil snapshot with ok attempt",
			state: &domain.HealthState{
				LastAttempt: &domain.SyncAttempt{Status: domain.SyncStatusOK},
			},
			minimum:    1,
			wantStatus: health.StatusDegraded,
			wantHTTP:   http.StatusOK,
			wantDeg:    true,
		},
		{
			name: "nil attempt with snapshot",
			state: &domain.HealthState{
				Snapshot: &domain.Snapshot{CardCount: count(10)},
			},
			minimum:    1,
			wantStatus: health.StatusDegraded,
			wantHTTP:   http.StatusOK,
			wantDeg:    true,
		},
		{
			name: "failed attempt keeps error/503 even with valid snapshot",
			state: &domain.HealthState{
				Snapshot:    &domain.Snapshot{CardCount: count(10)},
				LastAttempt: &domain.SyncAttempt{Status: domain.SyncStatusFailed},
			},
			minimum:    1,
			wantStatus: health.StatusError,
			wantHTTP:   http.StatusServiceUnavailable,
			wantDeg:    false,
		},
		{
			name: "unknown attempt status is error/503",
			state: &domain.HealthState{
				Snapshot:    &domain.Snapshot{CardCount: count(10)},
				LastAttempt: &domain.SyncAttempt{Status: domain.SyncStatus("weird")},
			},
			minimum:    1,
			wantStatus: health.StatusError,
			wantHTTP:   http.StatusServiceUnavailable,
			wantDeg:    false,
		},
		{
			name: "below threshold is degraded/200",
			state: &domain.HealthState{
				Snapshot:    &domain.Snapshot{CardCount: count(9)},
				LastAttempt: &domain.SyncAttempt{Status: domain.SyncStatusOK},
			},
			minimum:    10,
			wantStatus: health.StatusDegraded,
			wantHTTP:   http.StatusOK,
			wantDeg:    true,
		},
		{
			name: "at threshold is ok/200",
			state: &domain.HealthState{
				Snapshot:    &domain.Snapshot{CardCount: count(10)},
				LastAttempt: &domain.SyncAttempt{Status: domain.SyncStatusOK},
			},
			minimum:    10,
			wantStatus: health.StatusOK,
			wantHTTP:   http.StatusOK,
			wantDeg:    false,
		},
		{
			name: "negative minimum clamped to zero",
			state: &domain.HealthState{
				Snapshot:    &domain.Snapshot{CardCount: count(0)},
				LastAttempt: &domain.SyncAttempt{Status: domain.SyncStatusOK},
			},
			minimum:    -5,
			wantStatus: health.StatusOK,
			wantHTTP:   http.StatusOK,
			wantDeg:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker := health.NewThresholdChecker(tt.minimum)
			got := checker.Evaluate(tt.state)
			if got.Status != tt.wantStatus || got.HTTPStatus != tt.wantHTTP || got.Degraded != tt.wantDeg {
				t.Fatalf("Evaluate() = %+v, want {Status:%s HTTPStatus:%d Degraded:%v}",
					got, tt.wantStatus, tt.wantHTTP, tt.wantDeg)
			}
		})
	}
}

func TestIsHealthy(t *testing.T) {
	count := func(n int) *int { return &n }
	tests := []struct {
		name     string
		snapshot *domain.Snapshot
		attempt  *domain.SyncAttempt
		minimum  int
		want     bool
	}{
		{name: "nil snapshot", attempt: &domain.SyncAttempt{Status: domain.SyncStatusOK}, minimum: 1},
		{name: "nil attempt", snapshot: &domain.Snapshot{CardCount: count(10)}, minimum: 1},
		{name: "failed attempt", snapshot: &domain.Snapshot{CardCount: count(10)}, attempt: &domain.SyncAttempt{Status: domain.SyncStatusFailed}, minimum: 1},
		{name: "below threshold", snapshot: &domain.Snapshot{CardCount: count(9)}, attempt: &domain.SyncAttempt{Status: domain.SyncStatusOK}, minimum: 10},
		{name: "at threshold", snapshot: &domain.Snapshot{CardCount: count(10)}, attempt: &domain.SyncAttempt{Status: domain.SyncStatusOK}, minimum: 10, want: true},
		{name: "zero threshold", snapshot: &domain.Snapshot{CardCount: count(0)}, attempt: &domain.SyncAttempt{Status: domain.SyncStatusOK}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := health.IsHealthy(tt.snapshot, tt.attempt, tt.minimum); got != tt.want {
				t.Fatalf("IsHealthy() = %v, want %v", got, tt.want)
			}
		})
	}
}
