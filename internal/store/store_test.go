package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/store"
	"github.com/xalevagre7/riftapi/internal/store/storetest"
)

func openRawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open(%s): %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// --- Open + PRAGMAs + Migrations -------------------------------------------

func TestOpen_SetsWALMode(t *testing.T) {
	_, path := storetest.NewStore(t)
	db := openRawDB(t, path)

	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
}

func TestMigrate_IsIdempotent(t *testing.T) {
	_, path := storetest.NewStore(t)
	db := openRawDB(t, path)

	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate on already-migrated DB: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(1) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if n != 3 {
		t.Errorf("expected exactly 3 applied migrations, got %d", n)
	}
}

func TestMigrate_CreatesAllTables(t *testing.T) {
	_, path := storetest.NewStore(t)
	db := openRawDB(t, path)
	required := []string{"cards", "cards_fts", "sets", "sync_state", "schema_migrations"}
	for _, tbl := range required {
		var n int
		if err := db.QueryRow(`SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&n); err != nil {
			t.Fatalf("check table %s: %v", tbl, err)
		}
		if n != 1 {
			t.Errorf("expected table %q to exist", tbl)
		}
	}
}

func TestMigrate_UpgradesPreFTS5Database(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pre-fts5.db")
	db := openRawDB(t, path)
	if _, err := db.Exec(`
		CREATE TABLE cards (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			riftbound_id TEXT UNIQUE NOT NULL,
			public_code TEXT,
			set_id TEXT NOT NULL,
			collector_number INTEGER NOT NULL,
			name TEXT NOT NULL,
			clean_name TEXT NOT NULL DEFAULT '',
			payload JSON NOT NULL,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE sets (set_id TEXT PRIMARY KEY, card_count INTEGER NOT NULL, payload JSON NOT NULL);
		CREATE TABLE sync_state (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			published_at TIMESTAMP,
			published_card_count INTEGER,
			published_build_id TEXT,
			last_attempt_at TIMESTAMP,
			last_attempt_status TEXT,
			last_attempt_error TEXT
		);
		CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP);
		INSERT INTO schema_migrations(version) VALUES ('001'), ('002');
		INSERT INTO sync_state(id, published_at, published_card_count, published_build_id, last_attempt_at, last_attempt_status)
		VALUES (1, '2026-08-01 03:04:05', 1, 'old-build', '2026-08-01 03:04:05', 'ok');
	`); err != nil {
		t.Fatalf("seed pre-FTS5 DB: %v", err)
	}
	card := storetest.SampleCard("ogn-011", "Abandon", "OGN", 11)
	card.Text.Plain = "[Reaction] Counter a spell."
	payload, _ := json.Marshal(card)
	if _, err := db.Exec(
		`INSERT INTO cards (riftbound_id, set_id, collector_number, name, clean_name, payload) VALUES (?, ?, ?, ?, ?, ?)`,
		card.RiftboundID, card.Set.SetID, card.CollectorNumber, card.Name, card.Metadata.CleanName, payload,
	); err != nil {
		t.Fatalf("insert pre-FTS5 card: %v", err)
	}
	_ = db.Close()

	st := storetest.OpenStore(t, path)
	rows, total, err := st.SearchCards(context.Background(), "Counter spell", store.ListCardsOptions{})
	if err != nil {
		t.Fatalf("SearchCards after FTS5 upgrade: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].RiftboundID != "ogn-011" {
		t.Fatalf("upgraded FTS5 search = (%d, %v), want ogn-011", total, names(rows))
	}

	// Legacy SQLite CURRENT_TIMESTAMP row still parses cleanly.
	state, err := st.GetHealthState(context.Background())
	if err != nil {
		t.Fatalf("GetHealthState on legacy timestamp: %v", err)
	}
	if state.Snapshot == nil || state.Snapshot.PublishedAt == nil || state.Snapshot.PublishedAt.Format(time.RFC3339) != "2026-08-01T03:04:05Z" {
		t.Fatalf("PublishedAt = %v, want 2026-08-01T03:04:05Z", state.Snapshot)
	}
}

func TestMigrate_LegacySuccessfulStatePreservesFacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-success.db")
	seedLegacyDatabase(t, path, "ok", "2026-08-01T03:04:05Z", 42, "build-old", "", 3)
	s := storetest.OpenStore(t, path)
	state, err := s.GetHealthState(context.Background())
	if err != nil {
		t.Fatalf("GetHealthState: %v", err)
	}
	if state.Snapshot == nil || state.Snapshot.PublishedAt == nil || state.Snapshot.CardCount == nil || state.Snapshot.BuildID == nil {
		t.Fatalf("snapshot = %+v, want migrated publication facts", state.Snapshot)
	}
	if *state.Snapshot.CardCount != 42 || *state.Snapshot.BuildID != "build-old" {
		t.Fatalf("snapshot = %+v, want count 42/build-old", state.Snapshot)
	}
	if state.LastAttempt == nil || state.LastAttempt.Status != domain.SyncStatusOK || state.LastAttempt.AttemptedAt == nil {
		t.Fatalf("attempt = %+v, want migrated successful attempt", state.LastAttempt)
	}
	if !state.Snapshot.PublishedAt.Equal(*state.LastAttempt.AttemptedAt) {
		t.Errorf("publication time %v differs from attempt time %v", state.Snapshot.PublishedAt, state.LastAttempt.AttemptedAt)
	}
}

func TestMigrate_LegacyFailedStateDerivesOnlyCardCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-failed.db")
	seedLegacyDatabase(t, path, "failed", "2026-08-01T03:04:05Z", 999, "build-must-not-survive", "upstream down", 3)
	s := storetest.OpenStore(t, path)
	state, err := s.GetHealthState(context.Background())
	if err != nil {
		t.Fatalf("GetHealthState: %v", err)
	}
	if state.Snapshot == nil || state.Snapshot.CardCount == nil || *state.Snapshot.CardCount != 3 {
		t.Fatalf("snapshot = %+v, want derived count 3", state.Snapshot)
	}
	if state.Snapshot.PublishedAt != nil || state.Snapshot.BuildID != nil {
		t.Fatalf("snapshot = %+v, want null publication time/build ID", state.Snapshot)
	}
	if state.LastAttempt == nil || state.LastAttempt.Status != domain.SyncStatusFailed || state.LastAttempt.Error == nil || *state.LastAttempt.Error != "upstream down" {
		t.Fatalf("attempt = %+v, want preserved failure", state.LastAttempt)
	}
}

func seedLegacyDatabase(t *testing.T, path, status, timestamp string, cardCount int, buildID, lastError string, storedCards int) {
	t.Helper()
	db := openRawDB(t, path)
	if _, err := db.Exec(`
		CREATE TABLE cards (id INTEGER PRIMARY KEY, riftbound_id TEXT, set_id TEXT DEFAULT '', collector_number INTEGER DEFAULT 0, name TEXT DEFAULT '', clean_name TEXT DEFAULT '', payload JSON DEFAULT '{}');
		CREATE TABLE sets (set_id TEXT PRIMARY KEY, card_count INTEGER, payload JSON);
		CREATE TABLE sync_state (id INTEGER PRIMARY KEY CHECK (id = 1), last_sync_at TIMESTAMP, last_status TEXT, last_card_count INTEGER, last_build_id TEXT, last_error TEXT);
		CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP);
		INSERT INTO schema_migrations(version) VALUES ('001');
		INSERT INTO sync_state(id,last_sync_at,last_status,last_card_count,last_build_id,last_error) VALUES (1,?,?,?,?,?);
	`, timestamp, status, cardCount, buildID, lastError); err != nil {
		t.Fatalf("seed legacy DB: %v", err)
	}
	for i := range storedCards {
		if _, err := db.Exec(`INSERT INTO cards(riftbound_id) VALUES (?)`, fmt.Sprintf("card-%d", i)); err != nil {
			t.Fatalf("seed card: %v", err)
		}
	}
}

// --- Cards / FTS5 / LIKE escaping / Filters / Variants / Keywords ----------

func TestStore_GetCardByRiftboundID(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()
	if _, err := s.GetCardByRiftboundID(ctx, "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected ErrNoRows, got %v", err)
	}
	storetest.SeedSnapshot(t, s, []*domain.Card{storetest.SampleCard("ogn-011", "Abandon", "OGN", 11)}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 1)}, "b1")
	got, err := s.GetCardByRiftboundID(ctx, "OGN-011")
	if err != nil || got.Name != "Abandon" {
		t.Fatalf("case-insensitive lookup = (%+v, %v), want Abandon", got, err)
	}
}

func TestStore_SearchCardsByName_EscapesLikeWildcards(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()
	cards := []*domain.Card{
		storetest.SampleCard("ogn-001", "100% Fury", "OGN", 1),
		storetest.SampleCard("ogn-002", "Alpha_One", "OGN", 2),
		storetest.SampleCard("ogn-003", `Slash\Back`, "OGN", 3),
		storetest.SampleCard("ogn-004", "1000 Fury", "OGN", 4),
		storetest.SampleCard("ogn-005", "AlphaXOne", "OGN", 5),
	}
	storetest.SeedSnapshot(t, s, cards, []*domain.Set{storetest.SampleSet("OGN", "Origins", len(cards))}, "b1")

	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"%", []string{"100% Fury"}},
		{"_", []string{"Alpha_One"}},
		{`\`, []string{`Slash\Back`}},
		{"100%", []string{"100% Fury"}},
		{"Alpha_", []string{"Alpha_One"}},
	} {
		rows, err := s.SearchCardsByName(ctx, tc.query, 0)
		if err != nil {
			t.Fatalf("SearchCardsByName(%q): %v", tc.query, err)
		}
		if got := names(rows); !slices.Equal(got, tc.want) {
			t.Errorf("SearchCardsByName(%q) = %v, want %v", tc.query, got, tc.want)
		}
	}
}

func TestStore_SearchCards_FTS5RankingAndSafeQueries(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()

	c1 := storetest.SampleCard("ogn-001", "Fireball", "OGN", 1)
	c1.Text.Plain = "Deal 3 damage to a unit."
	c2 := storetest.SampleCard("ogn-002", "Spark", "OGN", 2)
	c2.Text.Plain = "Unlike Fireball, deal only 1 damage."
	c3 := storetest.SampleCard("ogn-003", "Kai'Sa, Void", "OGN", 3)
	c3.Metadata.CleanName = "kaisa void"
	c3.Text.Plain = "Non-combat damage trigger."

	storetest.SeedSnapshot(t, s, []*domain.Card{c1, c2, c3}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 3)}, "b1")

	// Name match should rank ahead of rules-text-only match.
	rows, total, err := s.SearchCards(ctx, "Fireball", store.ListCardsOptions{})
	if err != nil {
		t.Fatalf("SearchCards(Fireball): %v", err)
	}
	if total != 2 || len(rows) != 2 || rows[0].RiftboundID != "ogn-001" {
		t.Fatalf("ranked results = %v (total=%d), want ogn-001 first", names(rows), total)
	}

	// Apostrophe & collapsed clean_name queries both match Kai'Sa.
	for _, q := range []string{"Kai'Sa", "kaisa", "non-combat", `"Fireball" AND NOT Spark`, "fireball (test)"} {
		_, _, err := s.SearchCards(ctx, q, store.ListCardsOptions{})
		if err != nil {
			t.Errorf("SearchCards(%q) returned unexpected syntax error: %v", q, err)
		}
	}
	rows, total, _ = s.SearchCards(ctx, "kaisa", store.ListCardsOptions{})
	if total != 1 || rows[0].RiftboundID != "ogn-003" {
		t.Errorf("SearchCards(kaisa) = %v (total=%d), want ogn-003", names(rows), total)
	}

	// Punctuation-only query returns empty result without error.
	rows, total, err = s.SearchCards(ctx, "!!! --- ***", store.ListCardsOptions{})
	if err != nil || total != 0 || len(rows) != 0 {
		t.Errorf("punctuation query = (%v, %d, %v), want empty/nil", rows, total, err)
	}
}

func TestStore_ListCards_ComposableFilters(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()

	tagsIonia := []string{"Ionia"}
	tagsZaun := []string{"Zaun"}
	c1 := storetest.SampleCard("ogn-305", "Ahri, Overnumbered", "OGN", 305)
	c1.Classification = domain.Classification{Type: "Unit", Rarity: "Showcase", Domain: []string{"Mind"}}
	c1.Attributes = &domain.Attributes{Energy: storetest.IntPtr(2), Might: storetest.IntPtr(3), Power: storetest.IntPtr(1)}
	c1.Tags = &tagsIonia
	c1.Metadata.Overnumbered = true
	c1.Metadata.AlternateArt = true

	c2 := storetest.SampleCard("unl-002", "Lux, Signature", "UNL", 2)
	c2.Classification = domain.Classification{Type: "Unit", Rarity: "Showcase", Domain: []string{"Order"}}
	c2.Attributes = &domain.Attributes{Energy: storetest.IntPtr(3), Might: storetest.IntPtr(2), Power: storetest.IntPtr(1)}
	c2.Tags = &tagsZaun
	c2.Metadata.Signature = true

	storetest.SeedSnapshot(t, s, []*domain.Card{c1, c2}, []*domain.Set{
		storetest.SampleSet("OGN", "Origins", 1),
		storetest.SampleSet("UNL", "Unleashed", 1),
	}, "b1")

	tTrue := true
	rows, total, err := s.ListCards(ctx, store.ListCardsOptions{
		Type:         "unit",
		Rarity:       "showcase",
		Domain:       "mind",
		Tag:          "ionia",
		Energy:       storetest.IntPtr(2),
		Might:        storetest.IntPtr(3),
		Power:        storetest.IntPtr(1),
		AlternateArt: &tTrue,
		Overnumbered: &tTrue,
	})
	if err != nil {
		t.Fatalf("ListCards filtered: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].RiftboundID != "ogn-305" {
		t.Fatalf("filtered rows = %v (total=%d), want [Ahri, Overnumbered]", names(rows), total)
	}

	rows, total, err = s.ListCards(ctx, store.ListCardsOptions{Signature: &tTrue})
	if err != nil || total != 1 || rows[0].RiftboundID != "unl-002" {
		t.Fatalf("signature filter = %v (total=%d, err=%v), want [Lux, Signature]", names(rows), total, err)
	}
}

func TestStore_ListCardVariantsAndKeywords(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()

	c1 := storetest.SampleCard("ogn-066", "Mystic Shot", "OGN", 66)
	c1.Text.Plain = "[Reaction] Deal 2 damage. [Predict]."
	c2 := storetest.SampleCard("ogn-066a", "Mystic Shot", "OGN", 66)
	c2.Text.Plain = "[Reaction] Deal 2 damage. [Assault 2]."
	c2.Metadata.AlternateArt = true
	c3 := storetest.SampleCard("ogn-011", "Abandon", "OGN", 11)
	c3.Text.Plain = "No keyword brackets."

	storetest.SeedSnapshot(t, s, []*domain.Card{c1, c2, c3}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 3)}, "b1")

	base, variants, err := s.ListCardVariants(ctx, "ogn-066a")
	if err != nil {
		t.Fatalf("ListCardVariants: %v", err)
	}
	if base.RiftboundID != "ogn-066a" || len(variants) != 2 || variants[0].RiftboundID != "ogn-066" || variants[1].RiftboundID != "ogn-066a" {
		t.Fatalf("variants = %+v, %+v; want base ogn-066a and [ogn-066, ogn-066a]", base, variants)
	}
	if _, _, err := s.ListCardVariants(ctx, "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing variant err = %v, want ErrNoRows", err)
	}

	keywords, err := s.ListKeywords(ctx)
	if err != nil {
		t.Fatalf("ListKeywords: %v", err)
	}
	want := []string{"Assault 2", "Predict", "Reaction"}
	if !slices.Equal(keywords, want) {
		t.Fatalf("ListKeywords = %v, want %v", keywords, want)
	}
}

func TestStore_DistinctAllowlistedFieldsRejectUnknown(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()
	if _, err := s.DistinctStringField(ctx, store.CardStringField(999)); err == nil {
		t.Error("expected error for unknown CardStringField")
	}
	if _, err := s.DistinctIntField(ctx, store.CardIntField(999)); err == nil {
		t.Error("expected error for unknown CardIntField")
	}
	if _, err := s.DistinctArrayField(ctx, store.CardArrayField(999)); err == nil {
		t.Error("expected error for unknown CardArrayField")
	}
}

func TestStore_SyncSnapshot_DiffAndLargeCatalog(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()

	c1 := storetest.SampleCard("ogn-001", "One", "OGN", 1)
	c2 := storetest.SampleCard("ogn-002", "Two", "OGN", 2)
	diff1 := storetest.SeedSnapshot(t, s, []*domain.Card{c1, c2}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 2)}, "b1")
	if !slices.Equal(diff1.Added, []string{"ogn-001", "ogn-002"}) || len(diff1.Updated) != 0 || len(diff1.Removed) != 0 {
		t.Fatalf("initial diff = %+v", diff1)
	}

	// Identical re-sync reports no changes.
	diff2 := storetest.SeedSnapshot(t, s, []*domain.Card{c1, c2}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 2)}, "b1")
	if diff2.Changed() {
		t.Fatalf("unchanged diff reported changes: %+v", diff2)
	}

	// Update c1, remove c2, add c3.
	c1Updated := storetest.SampleCard("ogn-001", "One Revised", "OGN", 1)
	c3 := storetest.SampleCard("ogn-003", "Three", "OGN", 3)
	diff3 := storetest.SeedSnapshot(t, s, []*domain.Card{c1Updated, c3}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 2)}, "b2")
	if !slices.Equal(diff3.Added, []string{"ogn-003"}) || !slices.Equal(diff3.Updated, []string{"ogn-001"}) || !slices.Equal(diff3.Removed, []string{"ogn-002"}) {
		t.Fatalf("changed diff = %+v", diff3)
	}

	// Verify >1000 cards succeed via temp-table replace (avoids SQLite bind limit).
	large := make([]*domain.Card, 1200)
	for i := range large {
		large[i] = storetest.SampleCard(fmt.Sprintf("ogn-%04d", i+1), "Card "+strconv.Itoa(i+1), "OGN", i+1)
	}
	if _, err := s.SyncSnapshot(ctx, large, []*domain.Set{storetest.SampleSet("OGN", "Origins", len(large))}, store.SnapshotMetadata{BuildID: "b-large"}); err != nil {
		t.Fatalf("SyncSnapshot(1200 cards): %v", err)
	}
	if count, err := s.CountCards(ctx); err != nil || count != 1200 {
		t.Fatalf("CountCards = (%d, %v), want 1200", count, err)
	}
}

func TestStore_SyncSnapshot_WritesCanonicalRFC3339Timestamps(t *testing.T) {
	s, path := storetest.NewStore(t)
	storetest.SeedSnapshot(t, s, []*domain.Card{storetest.SampleCard("ogn-001", "One", "OGN", 1)}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 1)}, "b1")
	db := openRawDB(t, path)
	var pubAt, attAt string
	if err := db.QueryRow(`SELECT published_at, last_attempt_at FROM sync_state WHERE id = 1`).Scan(&pubAt, &attAt); err != nil {
		t.Fatalf("read sync_state raw timestamps: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, pubAt); err != nil {
		t.Errorf("published_at %q is not canonical RFC3339: %v", pubAt, err)
	}
	if _, err := time.Parse(time.RFC3339, attAt); err != nil {
		t.Errorf("last_attempt_at %q is not canonical RFC3339: %v", attAt, err)
	}
	if err := s.MarkSyncFailed(context.Background(), errors.New("boom")); err != nil {
		t.Fatalf("MarkSyncFailed: %v", err)
	}
	if err := db.QueryRow(`SELECT last_attempt_at FROM sync_state WHERE id = 1`).Scan(&attAt); err != nil {
		t.Fatalf("read failed timestamp: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, attAt); err != nil {
		t.Errorf("failed last_attempt_at %q is not canonical RFC3339: %v", attAt, err)
	}
}

func TestStore_SyncSnapshot_RejectsEmptyAndDuplicateAndRollsBack(t *testing.T) {
	s, path := storetest.NewStore(t)
	ctx := context.Background()
	oldCard := storetest.SampleCard("ogn-001", "Old", "OGN", 1)
	oldSet := storetest.SampleSet("OGN", "Origins", 1)
	storetest.SeedSnapshot(t, s, []*domain.Card{oldCard}, []*domain.Set{oldSet}, "old-build")

	if _, err := s.SyncSnapshot(ctx, nil, []*domain.Set{oldSet}, store.SnapshotMetadata{}); err == nil {
		t.Fatal("accepted empty snapshot")
	}
	if _, err := s.SyncSnapshot(ctx, []*domain.Card{
		storetest.SampleCard("UNL-001", "New", "UNL", 1),
		storetest.SampleCard("unl-001", "Dup", "UNL", 1),
	}, []*domain.Set{storetest.SampleSet("UNL", "Unleashed", 2)}, store.SnapshotMetadata{}); err == nil {
		t.Fatal("accepted duplicate Riftbound ID")
	}

	// Trigger failure on sets insert rolls back card + FTS + metadata writes.
	db := openRawDB(t, path)
	if _, err := db.Exec(`CREATE TRIGGER fail_snapshot_set BEFORE INSERT ON sets BEGIN SELECT RAISE(ABORT, 'forced set failure'); END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if _, err := s.SyncSnapshot(ctx, []*domain.Card{storetest.SampleCard("unl-001", "New", "UNL", 1)}, []*domain.Set{storetest.SampleSet("UNL", "Unleashed", 1)}, store.SnapshotMetadata{BuildID: "new-build"}); err == nil {
		t.Fatal("expected rollback error on set trigger")
	}
	if got, err := s.GetCardByRiftboundID(ctx, "ogn-001"); err != nil || got.Name != "Old" {
		t.Fatalf("old card lost after rollback: %+v, %v", got, err)
	}
	if _, total, err := s.SearchCards(ctx, "Old", store.ListCardsOptions{}); err != nil || total != 1 {
		t.Fatalf("FTS5 index out of sync after rollback: total=%d err=%v", total, err)
	}
	state, _ := s.GetHealthState(ctx)
	if state.Snapshot == nil || state.Snapshot.BuildID == nil || *state.Snapshot.BuildID != "old-build" {
		t.Fatalf("state lost after rollback: %+v", state)
	}
}

func TestStore_MarkSyncFailedPreservesSnapshot(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()
	storetest.SeedSnapshot(t, s, []*domain.Card{storetest.SampleCard("ogn-001", "One", "OGN", 1)}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 1)}, "build-abc")
	if err := s.MarkSyncFailed(ctx, errors.New("upstream returned 503")); err != nil {
		t.Fatalf("MarkSyncFailed: %v", err)
	}
	got, err := s.GetHealthState(ctx)
	if err != nil {
		t.Fatalf("GetHealthState: %v", err)
	}
	if got.Snapshot == nil || got.Snapshot.BuildID == nil || *got.Snapshot.BuildID != "build-abc" {
		t.Fatalf("snapshot changed after failure: %+v", got.Snapshot)
	}
	if got.LastAttempt == nil || got.LastAttempt.Status != domain.SyncStatusFailed || got.LastAttempt.Error == nil || *got.LastAttempt.Error != "upstream returned 503" {
		t.Fatalf("attempt = %+v, want failed", got.LastAttempt)
	}
}

func TestStore_ListSetsAndGetRandomCard(t *testing.T) {
	s, _ := storetest.NewStore(t)
	ctx := context.Background()
	if _, err := s.GetRandomCard(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("empty GetRandomCard err = %v, want ErrNoRows", err)
	}
	if _, err := s.GetSetByID(ctx, "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing GetSetByID err = %v, want ErrNoRows", err)
	}
	cards := []*domain.Card{
		storetest.SampleCard("ogn-001", "One", "OGN", 1),
		storetest.SampleCard("unl-001", "Two", "UNL", 1),
	}
	sets := []*domain.Set{
		storetest.SampleSet("OGN", "Origins", 1),
		storetest.SampleSet("UNL", "Unleashed", 1),
	}
	storetest.SeedSnapshot(t, s, cards, sets, "b1")
	gotSets, total, err := s.ListSets(ctx, store.ListSetsOptions{Page: 1, Size: 1})
	if err != nil || total != 2 || len(gotSets) != 1 || gotSets[0].SetID != "OGN" {
		t.Fatalf("ListSets = (%+v, %d, %v), want OGN with total 2", gotSets, total, err)
	}
}

func names(rows []*store.CardRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out
}
