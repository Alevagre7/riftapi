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
	"strings"
	"testing"
	"time"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/store"
)

// --- helpers ---------------------------------------------------------------

// newTestStore returns a Store backed by a fresh SQLite file in a
// per-test temp directory. The store is closed automatically when the
// test ends.
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "riftapi.db")
	s, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func sampleCard(t *testing.T, id, name, setID string, n int) (store.CardRow, []byte) {
	t.Helper()
	card := domain.Card{
		ID:              id,
		Name:            name,
		RiftboundID:     id,
		CollectorNumber: n,
		Classification:  domain.Classification{Type: "Unit", Rarity: "Common", Domain: []string{"Fury"}},
		Text:            domain.Text{Rich: "<p>rules</p>", Plain: "rules"},
		Set:             domain.CardSet{SetID: setID, Label: setID},
		Media:           domain.Media{ImageURL: "https://example/" + id + ".png"},
		Metadata:        domain.Metadata{CleanName: name, AlternateArt: false, Overnumbered: false, Signature: false},
		Orientation:     "portrait",
	}
	payload, err := json.Marshal(&card)
	if err != nil {
		t.Fatalf("marshal card: %v", err)
	}
	return store.CardRow{
		RiftboundID:     id,
		PublicCode:      id + "/" + "298",
		SetID:           setID,
		CollectorNumber: n,
		Name:            name,
		CleanName:       strings.ToLower(name),
		Payload:         payload,
	}, payload
}

func sampleSet(t *testing.T, setID string, count int) (store.SetRow, []byte) {
	t.Helper()
	set := domain.Set{
		ID:        setID,
		Name:      setID,
		SetID:     setID,
		CardCount: &count,
	}
	payload, err := json.Marshal(&set)
	if err != nil {
		t.Fatalf("marshal set: %v", err)
	}
	return store.SetRow{
		SetID:     setID,
		CardCount: count,
		Payload:   payload,
	}, payload
}

func seedCardRow(t *testing.T, s *store.Store, row store.CardRow) {
	t.Helper()
	var publicCode any
	if row.PublicCode != "" {
		publicCode = row.PublicCode
	}
	if _, err := s.DB().ExecContext(context.Background(), `
		INSERT INTO cards (riftbound_id, public_code, set_id, collector_number, name, clean_name, payload)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, row.RiftboundID, publicCode, row.SetID, row.CollectorNumber, row.Name, row.CleanName, row.Payload); err != nil {
		t.Fatalf("seed card %s: %v", row.RiftboundID, err)
	}
}

func seedSetRow(t *testing.T, s *store.Store, row store.SetRow) {
	t.Helper()
	if _, err := s.DB().ExecContext(context.Background(), `
		INSERT INTO sets (set_id, card_count, payload) VALUES (?, ?, ?)
	`, row.SetID, row.CardCount, row.Payload); err != nil {
		t.Fatalf("seed set %s: %v", row.SetID, err)
	}
}

func sampleDomainCard(t *testing.T, id, name, setID string, n int) *domain.Card {
	t.Helper()
	row, payload := sampleCard(t, id, name, setID, n)
	var card domain.Card
	if err := json.Unmarshal(payload, &card); err != nil {
		t.Fatalf("unmarshal card fixture: %v", err)
	}
	card.PublicCode = row.PublicCode
	return &card
}

func sampleDomainSet(t *testing.T, setID string, count int) *domain.Set {
	t.Helper()
	_, payload := sampleSet(t, setID, count)
	var set domain.Set
	if err := json.Unmarshal(payload, &set); err != nil {
		t.Fatalf("unmarshal set fixture: %v", err)
	}
	return &set
}

func seedStateOK(t *testing.T, s *store.Store, ctx context.Context, cardCount int, buildID string) {
	t.Helper()
	var build any
	if buildID != "" {
		build = buildID
	}
	if _, err := s.DB().ExecContext(ctx, `
		UPDATE sync_state
		SET published_at = CURRENT_TIMESTAMP,
		    published_card_count = ?,
		    published_build_id = ?,
		    last_attempt_at = CURRENT_TIMESTAMP,
		    last_attempt_status = 'ok',
		    last_attempt_error = NULL
		WHERE id = 1
	`, cardCount, build); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func snapshotMatches(state *domain.HealthState, cardCount int, buildID string) bool {
	if state == nil || state.Snapshot == nil || state.Snapshot.CardCount == nil ||
		*state.Snapshot.CardCount != cardCount {
		return false
	}
	if buildID == "" {
		return state.Snapshot.BuildID == nil
	}
	return state.Snapshot.BuildID != nil && *state.Snapshot.BuildID == buildID
}

func stateSnapshotOK(state *domain.HealthState, cardCount int, buildID string) bool {
	return snapshotMatches(state, cardCount, buildID) && state.LastAttempt != nil &&
		state.LastAttempt.Status == domain.SyncStatusOK
}

// --- Open + WAL ------------------------------------------------------------

func TestOpen_SetsWALMode(t *testing.T) {
	s := newTestStore(t)
	mode, err := s.JournalMode(context.Background())
	if err != nil {
		t.Fatalf("JournalMode: %v", err)
	}
	if mode != "wal" {
		t.Errorf("expected journal_mode=wal, got %q", mode)
	}
}

func TestOpen_PathIsAccessible(t *testing.T) {
	s := newTestStore(t)
	if s.Path() == "" {
		t.Errorf("expected non-empty path")
	}
}

func TestMigrate_IsIdempotent(t *testing.T) {
	s := newTestStore(t)

	// The store already ran Migrate() inside Open. Calling Migrate
	// again must succeed and leave the schema_migrations table
	// untouched.
	if err := store.Migrate(context.Background(), s.DB()); err != nil {
		t.Fatalf("Migrate on already-migrated DB: %v", err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(1) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if n != 2 {
		t.Errorf("expected exactly 2 applied migrations, got %d", n)
	}
}
func TestMigrate_LegacySuccessfulStatePreservesFacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-success.db")
	seedLegacyDatabase(t, path, "ok", "2026-08-01T03:04:05Z", 42, "build-old", "", 3)
	s := openMigratedStore(t, path)
	state, err := s.State().Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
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
	if err := store.Migrate(context.Background(), s.DB()); err != nil {
		t.Fatalf("idempotent Migrate: %v", err)
	}
}

func TestMigrate_LegacyFailedStateDerivesOnlyCardCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-failed.db")
	seedLegacyDatabase(t, path, "failed", "2026-08-01T03:04:05Z", 999, "build-must-not-survive", "upstream down", 3)
	s := openMigratedStore(t, path)
	state, err := s.State().Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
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
	if state.LastAttempt.AttemptedAt == nil || state.LastAttempt.AttemptedAt.Format(time.RFC3339) != "2026-08-01T03:04:05Z" {
		t.Fatalf("attempted_at = %v, want legacy failure timestamp", state.LastAttempt.AttemptedAt)
	}
	if err := store.Migrate(context.Background(), s.DB()); err != nil {
		t.Fatalf("idempotent Migrate: %v", err)
	}
}

func openMigratedStore(t *testing.T, path string) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func seedLegacyDatabase(t *testing.T, path, status, timestamp string, cardCount int, buildID, lastError string, storedCards int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE cards (id INTEGER PRIMARY KEY, riftbound_id TEXT);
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

func TestMigrate_CreatesAllTables(t *testing.T) {
	s := newTestStore(t)
	required := []string{"cards", "sets", "sync_state", "schema_migrations"}
	for _, tbl := range required {
		var n int
		err := s.DB().QueryRow(
			`SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name=?`, tbl,
		).Scan(&n)
		if err != nil {
			t.Fatalf("check table %s: %v", tbl, err)
		}
		if n != 1 {
			t.Errorf("expected table %q to exist", tbl)
		}
	}
	rows, err := s.DB().Query(`PRAGMA table_info(sync_state)`)
	if err != nil {
		t.Fatalf("table_info: %v", err)
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		columns[name] = true
	}
	for _, name := range []string{"published_at", "published_card_count", "published_build_id", "last_attempt_at", "last_attempt_status", "last_attempt_error"} {
		if !columns[name] {
			t.Errorf("sync_state missing split column %q", name)
		}
	}
	for _, name := range []string{"last_sync_at", "last_card_count", "last_build_id", "last_status", "last_error"} {
		if columns[name] {
			t.Errorf("sync_state retains obsolete column %q", name)
		}
	}
}

// --- CardRepo --------------------------------------------------------------

func TestCardRepo_GetByRiftboundID_NotFound(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	_, err := repo.GetByRiftboundID(context.Background(), "missing")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("expected sql.ErrNoRows, got %v", err)
	}
}

func TestCardRepo_GetByRiftboundID_CaseInsensitive(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	row, _ := sampleCard(t, "ogn-011", "Abandon", "OGN", 11)
	seedCardRow(t, s, row)
	if _, err := repo.GetByRiftboundID(context.Background(), "OGN-011"); err != nil {
		t.Errorf("case-insensitive lookup failed: %v", err)
	}
}

func TestCardRepo_GetByName(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	ctx := context.Background()
	row, _ := sampleCard(t, "ogn-011", "Abandon", "OGN", 11)
	seedCardRow(t, s, row)
	got, err := repo.GetByName(ctx, "Abandon")
	if err != nil {
		t.Fatalf("GetByName: %v", err)
	}
	if got.RiftboundID != "ogn-011" {
		t.Errorf("RiftboundID = %q, want ogn-011", got.RiftboundID)
	}
}

func TestCardRepo_SearchByName(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	ctx := context.Background()
	for _, c := range []struct{ id, name string }{
		{"ogn-001", "Abandon"},
		{"ogn-002", "Abyssal"},
		{"ogn-003", "Master Yi"},
		{"ogn-004", "Fury Charger"},
	} {
		row, _ := sampleCard(t, c.id, c.name, "OGN", 0)
		seedCardRow(t, s, row)
	}

	// "ab" should match "Abandon" and "Abyssal" but not the others.
	got, err := repo.SearchByName(ctx, "ab", 0)
	if err != nil {
		t.Fatalf("SearchByName: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("expected 2 matches for 'ab', got %d: %+v", len(got), names(got))
	}
}

func TestCardRepo_SearchByName_AlsoMatchesCleanName(t *testing.T) {
	// "Jinx, Loose Cannon" is stored with name="Jinx, Loose Cannon" and
	// clean_name="jinx loose cannon". A search for "loose" should
	// match the clean_name even though the literal name has a comma.
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	row, _ := sampleCard(t, "ogn-066", "Jinx, Loose Cannon", "OGN", 66)
	seedCardRow(t, s, row)
	got, err := repo.SearchByName(context.Background(), "loose", 0)
	if err != nil {
		t.Fatalf("SearchByName: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("expected 1 match for 'loose' via clean_name, got %d", len(got))
	}
}

func TestCardRepo_SearchText_MatchesName(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	ctx := context.Background()

	// Seed a card with a name and a different rules text. The
	// rules text does NOT contain the name, so the old
	// name-blind SearchText would have returned 0 for the name
	// query.
	row, _ := sampleCard(t, "ogn-011", "Abandon", "OGN", 11)
	seedCardRow(t, s, row)

	// Name match: SearchText should find "Abandon" by its name
	// even though the rules text doesn't contain the word.
	rows, total, err := repo.SearchText(ctx, "Abandon", store.ListCardsOptions{})
	if err != nil {
		t.Fatalf("SearchText: %v", err)
	}
	if total != 1 {
		t.Errorf("SearchText('Abandon') total = %d, want 1 (name match)", total)
	}
	if len(rows) != 1 || rows[0].Name != "Abandon" {
		t.Errorf("SearchText('Abandon') rows = %+v, want [{Name: Abandon}]", rows)
	}

	// clean_name match: punctuation is stripped from clean_name,
	// so a query without the comma should still find a name
	// that has one. ("Ahri, Inquisitive" → clean_name
	// "ahri inquisitive".)
	row, _ = sampleCard(t, "ogn-119", "Ahri, Inquisitive", "OGN", 119)
	seedCardRow(t, s, row)
	rows, total, err = repo.SearchText(ctx, "inquisitive", store.ListCardsOptions{})
	if err != nil {
		t.Fatalf("SearchText: %v", err)
	}
	if total < 1 {
		t.Errorf("SearchText('inquisitive') total = %d, want >= 1 (clean_name match)", total)
	}

	// Negative case: a query that matches nothing returns 0.
	rows, total, err = repo.SearchText(ctx, "nonexistent_word_xyz", store.ListCardsOptions{})
	if err != nil {
		t.Fatalf("SearchText: %v", err)
	}
	if total != 0 {
		t.Errorf("SearchText('nonexistent_word_xyz') total = %d, want 0", total)
	}
}

func TestCardRepo_SearchByName_RespectsLimit(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	ctx := context.Background()
	for i := 1; i <= 5; i++ {
		row, _ := sampleCard(t, "ogn-00"+strconv.Itoa(i), "Aether "+strconv.Itoa(i), "OGN", i)
		seedCardRow(t, s, row)
	}
	got, err := repo.SearchByName(ctx, "Aether", 2)
	if err != nil {
		t.Fatalf("SearchByName: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("expected limit=2 to return 2, got %d", len(got))
	}
}

func TestCardRepo_ListNames_Sorted(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	ctx := context.Background()
	for _, c := range []struct{ id, name string }{
		{"ogn-001", "Zephyr"},
		{"ogn-002", "Abandon"},
		{"ogn-003", "Master Yi"},
	} {
		row, _ := sampleCard(t, c.id, c.name, "OGN", 0)
		seedCardRow(t, s, row)
	}
	names, err := repo.ListNames(ctx)
	if err != nil {
		t.Fatalf("ListNames: %v", err)
	}
	want := []string{"Abandon", "Master Yi", "Zephyr"}
	if !slices.Equal(names, want) {
		t.Errorf("ListNames = %v, want %v", names, want)
	}
}

func TestCardRepo_ListNames_IsDistinct(t *testing.T) {
	s := newTestStore(t)
	repo := s.Cards()
	ctx := context.Background()
	for i, id := range []string{"ogn-001", "ogn-001a"} {
		row, _ := sampleCard(t, id, "Abandon", "OGN", i+1)
		seedCardRow(t, s, row)
	}
	names, err := repo.ListNames(ctx)
	if err != nil {
		t.Fatalf("ListNames: %v", err)
	}
	if !slices.Equal(names, []string{"Abandon"}) {
		t.Fatalf("ListNames = %v, want one distinct name", names)
	}
}

func TestCardRepo_Count(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	ctx := context.Background()
	if n, _ := repo.Count(ctx); n != 0 {
		t.Errorf("empty Count = %d, want 0", n)
	}
	for i := 1; i <= 3; i++ {
		row, _ := sampleCard(t, "ogn-00"+strconv.Itoa(i), "X"+strconv.Itoa(i), "OGN", i)
		seedCardRow(t, s, row)
	}
	if n, _ := repo.Count(ctx); n != 3 {
		t.Errorf("Count = %d, want 3", n)
	}
}

func TestCardRepo_GetRandomCard(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewCardRepo(s.DB())
	ctx := context.Background()

	// Empty store: ErrNoRows, not a panic.
	if _, err := repo.GetRandomCard(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("empty store: GetRandomCard = %v, want sql.ErrNoRows", err)
	}

	// Seed three cards and call repeatedly. Across N calls we
	// expect to see at least two distinct ids — strict-uniformity
	// tests are flaky and meaningless; we only assert that the
	// function is actually picking from the seed.
	ids := []string{"ogn-001", "ogn-002", "ogn-003"}
	for i, id := range ids {
		row, _ := sampleCard(t, id, "Name"+strconv.Itoa(i+1), "OGN", i+1)
		seedCardRow(t, s, row)
	}
	seen := make(map[string]bool)
	for i := 0; i < 50; i++ {
		row, err := repo.GetRandomCard(ctx)
		if err != nil {
			t.Fatalf("GetRandomCard: %v", err)
		}
		seen[row.RiftboundID] = true
	}
	if len(seen) < 2 {
		t.Errorf("GetRandomCard returned only %d distinct ids in 50 calls, want at least 2", len(seen))
	}
	for id := range seen {
		if !slices.Contains(ids, id) {
			t.Errorf("GetRandomCard returned unknown id %q", id)
		}
	}
}

// --- Store snapshot publication -------------------------------------------
func TestStore_SyncSnapshot_ReplacesAllTablesTogether(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	oldCard, _ := sampleCard(t, "ogn-001", "Old", "OGN", 1)
	oldSet, _ := sampleSet(t, "OGN", 1)
	seedCardRow(t, s, oldCard)
	seedSetRow(t, s, oldSet)
	seedStateOK(t, s, ctx, 1, "old-build")

	newCard := sampleDomainCard(t, "unl-001", "New", "UNL", 1)
	newSet := sampleDomainSet(t, "UNL", 1)
	if err := s.SyncSnapshot(ctx, []*domain.Card{newCard}, []*domain.Set{newSet}, store.SnapshotMetadata{BuildID: "new-build"}); err != nil {
		t.Fatalf("SyncSnapshot: %v", err)
	}
	if _, err := s.Cards().GetByRiftboundID(ctx, "ogn-001"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old card lookup error = %v, want ErrNoRows", err)
	}
	if _, err := s.Sets().GetByID(ctx, "OGN"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old set lookup error = %v, want ErrNoRows", err)
	}
	gotCard, err := s.Cards().GetByRiftboundID(ctx, "unl-001")
	if err != nil {
		t.Fatalf("new card lookup: %v", err)
	}
	wantCardPayload, err := json.Marshal(newCard)
	if err != nil {
		t.Fatalf("marshal expected card: %v", err)
	}
	if gotCard.RiftboundID != newCard.RiftboundID || gotCard.PublicCode != newCard.PublicCode || gotCard.SetID != newCard.Set.SetID || gotCard.CollectorNumber != newCard.CollectorNumber || gotCard.Name != newCard.Name || gotCard.CleanName != newCard.Metadata.CleanName || string(gotCard.Payload) != string(wantCardPayload) {
		t.Fatalf("new card = %+v, payload=%s; want exact card %+v, payload=%s", gotCard, gotCard.Payload, newCard, wantCardPayload)
	}
	gotSet, err := s.Sets().GetByID(ctx, "UNL")
	if err != nil {
		t.Fatalf("new set lookup: %v", err)
	}
	wantSetPayload, err := json.Marshal(newSet)
	if err != nil {
		t.Fatalf("marshal expected set: %v", err)
	}
	wantSetCount := 0
	if newSet.CardCount != nil {
		wantSetCount = *newSet.CardCount
	}
	if gotSet.SetID != newSet.SetID || gotSet.CardCount != wantSetCount || string(gotSet.Payload) != string(wantSetPayload) {
		t.Fatalf("new set = %+v, payload=%s; want exact set %+v, payload=%s", gotSet, gotSet.Payload, newSet, wantSetPayload)
	}
	state, err := s.State().Get(ctx)
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	if !stateSnapshotOK(state, 1, "new-build") {
		t.Fatalf("state = %+v, want successful new snapshot", state)
	}
}

func TestStore_SyncSnapshot_RejectsEmptyAndDuplicateWithoutMutation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cards []*domain.Card
	}{
		{name: "empty"},
		{name: "duplicate", cards: []*domain.Card{
			sampleDomainCard(t, "UNL-001", "New", "UNL", 1),
			sampleDomainCard(t, "unl-001", "Duplicate", "UNL", 1),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			oldCard, _ := sampleCard(t, "ogn-001", "Old", "OGN", 1)
			oldSet, _ := sampleSet(t, "OGN", 1)
			seedCardRow(t, s, oldCard)
			seedSetRow(t, s, oldSet)
			seedStateOK(t, s, ctx, 1, "old-build")
			if err := s.SyncSnapshot(ctx, tc.cards, []*domain.Set{sampleDomainSet(t, "UNL", len(tc.cards))}, store.SnapshotMetadata{BuildID: "new-build"}); err == nil {
				t.Fatal("SyncSnapshot accepted rejected candidate")
			}
			if got, err := s.Cards().GetByRiftboundID(ctx, "ogn-001"); err != nil || got.Name != oldCard.Name || string(got.Payload) != string(oldCard.Payload) {
				t.Fatalf("old card after rejection = %+v, err %v; want original card", got, err)
			}
			if got, err := s.Sets().GetByID(ctx, "OGN"); err != nil || got.CardCount != oldSet.CardCount || string(got.Payload) != string(oldSet.Payload) {
				t.Fatalf("old set after rejection = %+v, err %v; want original set", got, err)
			}
			if _, err := s.Cards().GetByRiftboundID(ctx, "unl-001"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("new card after rejection error = %v, want ErrNoRows", err)
			}
			if _, err := s.Sets().GetByID(ctx, "UNL"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("new set after rejection error = %v, want ErrNoRows", err)
			}
			state, err := s.State().Get(ctx)
			if err != nil {
				t.Fatalf("get state: %v", err)
			}
			if !stateSnapshotOK(state, 1, "old-build") {
				t.Fatalf("state after rejection = %+v, want old successful state", state)
			}
		})
	}
}

func TestStore_SyncSnapshot_RollsBackCardsWhenSetWriteFails(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	oldCard, _ := sampleCard(t, "ogn-001", "Old", "OGN", 1)
	oldSet, _ := sampleSet(t, "OGN", 1)
	seedCardRow(t, s, oldCard)
	seedSetRow(t, s, oldSet)
	seedStateOK(t, s, ctx, 1, "old-build")
	if _, err := s.DB().ExecContext(ctx, `CREATE TRIGGER fail_snapshot_set_write BEFORE INSERT ON sets BEGIN SELECT RAISE(ABORT, 'forced set write failure'); END;`); err != nil {
		t.Fatalf("create set failure trigger: %v", err)
	}
	if err := s.SyncSnapshot(ctx, []*domain.Card{sampleDomainCard(t, "unl-001", "New", "UNL", 1)}, []*domain.Set{sampleDomainSet(t, "UNL", 1)}, store.SnapshotMetadata{BuildID: "new-build"}); err == nil {
		t.Fatal("SyncSnapshot returned nil after forced Set write failure")
	}
	if got, err := s.Cards().GetByRiftboundID(ctx, "ogn-001"); err != nil || got.Name != oldCard.Name || string(got.Payload) != string(oldCard.Payload) {
		t.Fatalf("old card was not preserved: %+v, err %v", got, err)
	}
	if got, err := s.Sets().GetByID(ctx, "OGN"); err != nil || got.CardCount != oldSet.CardCount || string(got.Payload) != string(oldSet.Payload) {
		t.Fatalf("old set was not preserved: %+v, err %v", got, err)
	}
	if _, err := s.Cards().GetByRiftboundID(ctx, "unl-001"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("new card after rollback error = %v, want ErrNoRows", err)
	}
	if _, err := s.Sets().GetByID(ctx, "UNL"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("new set after rollback error = %v, want ErrNoRows", err)
	}
	state, err := s.State().Get(ctx)
	if err != nil || !stateSnapshotOK(state, 1, "old-build") {
		t.Fatalf("state = %+v, err %v, want old successful state", state, err)
	}
}

func TestStore_SyncSnapshot_RollsBackWhenSuccessMetadataWriteFails(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	oldCard, _ := sampleCard(t, "ogn-001", "Old", "OGN", 1)
	oldSet, _ := sampleSet(t, "OGN", 1)
	seedCardRow(t, s, oldCard)
	seedSetRow(t, s, oldSet)
	seedStateOK(t, s, ctx, 1, "old-build")
	if _, err := s.DB().ExecContext(ctx, `CREATE TRIGGER fail_snapshot_success_write BEFORE UPDATE ON sync_state WHEN NEW.last_attempt_status = 'ok' BEGIN SELECT RAISE(ABORT, 'forced success metadata failure'); END;`); err != nil {
		t.Fatalf("create success failure trigger: %v", err)
	}
	if err := s.SyncSnapshot(ctx, []*domain.Card{sampleDomainCard(t, "unl-001", "New", "UNL", 1)}, []*domain.Set{sampleDomainSet(t, "UNL", 1)}, store.SnapshotMetadata{BuildID: "new-build"}); err == nil {
		t.Fatal("SyncSnapshot returned nil after forced success metadata failure")
	}
	if got, err := s.Cards().GetByRiftboundID(ctx, "ogn-001"); err != nil || got.Name != oldCard.Name || string(got.Payload) != string(oldCard.Payload) {
		t.Fatalf("old card was not preserved: %+v, err %v", got, err)
	}
	if got, err := s.Sets().GetByID(ctx, "OGN"); err != nil || got.CardCount != oldSet.CardCount || string(got.Payload) != string(oldSet.Payload) {
		t.Fatalf("old set was not preserved: %+v, err %v", got, err)
	}
	if _, err := s.Cards().GetByRiftboundID(ctx, "unl-001"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("new card after rollback error = %v, want ErrNoRows", err)
	}
	if _, err := s.Sets().GetByID(ctx, "UNL"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("new set after rollback error = %v, want ErrNoRows", err)
	}
	state, err := s.State().Get(ctx)
	if err != nil || !stateSnapshotOK(state, 1, "old-build") {
		t.Fatalf("state = %+v, err %v, want old successful state", state, err)
	}
}

// --- SetRepo ---------------------------------------------------------------

func TestSetRepo_GetByID_NotFound(t *testing.T) {
	s := newTestStore(t)
	repo := store.NewSetRepo(s.DB())
	_, err := repo.GetByID(context.Background(), "missing")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("expected sql.ErrNoRows, got %v", err)
	}
}

// --- StateRepo -------------------------------------------------------------

func TestStateRepo_InitialStateIsEmpty(t *testing.T) {
	s := newTestStore(t)
	got, err := s.State().Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Snapshot != nil || got.LastAttempt != nil {
		t.Fatalf("state = %+v, want no Snapshot or attempt", got)
	}
}

func TestStateRepo_MarkFailedPreservesSnapshot(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedStateOK(t, s, ctx, 1178, "build-abc")
	if err := s.State().MarkFailed(ctx, errors.New("upstream returned 503")); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}
	got, err := s.State().Get(ctx)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !snapshotMatches(got, 1178, "build-abc") {
		t.Fatalf("snapshot changed after failed attempt: %+v", got)
	}
	if got.LastAttempt == nil || got.LastAttempt.Status != domain.SyncStatusFailed || got.LastAttempt.Error == nil || *got.LastAttempt.Error != "upstream returned 503" {
		t.Fatalf("attempt = %+v, want failed error", got.LastAttempt)
	}
}

func TestStateRepo_FailedAttemptTimeIsRecent(t *testing.T) {
	s := newTestStore(t)
	before := time.Now().UTC().Add(-time.Second)
	if err := s.State().MarkFailed(context.Background(), errors.New("boom")); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}
	after := time.Now().UTC().Add(time.Second)
	got, _ := s.State().Get(context.Background())
	if got.LastAttempt == nil || got.LastAttempt.AttemptedAt == nil {
		t.Fatalf("attempt = %+v, want timestamp", got.LastAttempt)
	}
	if got.LastAttempt.AttemptedAt.Before(before) || got.LastAttempt.AttemptedAt.After(after) {
		t.Errorf("AttemptedAt = %v, want between %v and %v", got.LastAttempt.AttemptedAt, before, after)
	}
}

// --- utilities -------------------------------------------------------------

func names(rows []*store.CardRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Name)
	}
	return out
}
