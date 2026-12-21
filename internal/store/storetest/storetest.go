// Package storetest provides shared SQLite test helpers for riftapi test
// suites without exposing *sql.DB on the production Store type.
package storetest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/store"
)

// NewStore opens a fresh SQLite database in a per-test temp directory and
// registers Close via t.Cleanup. It returns both the Store and its file path.
func NewStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "riftapi.db")
	st := OpenStore(t, path)
	return st, path
}

// OpenStore opens the SQLite database at path and registers Close via t.Cleanup.
func OpenStore(t *testing.T, path string) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("store.Open(%s): %v", path, err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// SeedSnapshot commits a complete Gallery Snapshot for tests and returns its diff.
func SeedSnapshot(t *testing.T, st *store.Store, cards []*domain.Card, sets []*domain.Set, buildID string) store.SnapshotDiff {
	t.Helper()
	diff, err := st.SyncSnapshot(context.Background(), cards, sets, store.SnapshotMetadata{BuildID: buildID})
	if err != nil {
		t.Fatalf("SyncSnapshot: %v", err)
	}
	return diff
}

// IntPtr returns a pointer to n.
func IntPtr(n int) *int { return &n }

// StrPtr returns a pointer to s.
func StrPtr(s string) *string { return &s }

// SampleCard builds a valid minimal domain.Card for tests.
func SampleCard(id, name, setID string, collectorNumber int) *domain.Card {
	return &domain.Card{
		ID:              id,
		Name:            name,
		RiftboundID:     id,
		PublicCode:      id + "/298",
		CollectorNumber: collectorNumber,
		Classification: domain.Classification{
			Type:   "Unit",
			Rarity: "Common",
			Domain: []string{"Fury"},
		},
		Text: domain.Text{
			Rich:  "<p>rules</p>",
			Plain: "rules",
		},
		Set:         domain.CardSet{SetID: setID, Label: setID},
		Media:       domain.Media{ImageURL: "https://example/" + id + ".png"},
		Orientation: "portrait",
		Metadata: domain.Metadata{
			CleanName: strings.ToLower(name),
		},
	}
}

// SampleSet builds a valid domain.Set for tests.
func SampleSet(setID, name string, cardCount int) *domain.Set {
	return &domain.Set{
		ID:        setID,
		Name:      name,
		SetID:     setID,
		CardCount: IntPtr(cardCount),
	}
}
