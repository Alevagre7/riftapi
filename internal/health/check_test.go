package health_test

import (
	"testing"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/health"
)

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
