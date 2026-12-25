package scrape_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/health"
	"github.com/xalevagre7/riftapi/internal/scrape"
	"github.com/xalevagre7/riftapi/internal/store/storetest"
)

type recordingSender struct {
	mu   sync.Mutex
	msgs []string
}

func (s *recordingSender) Send(_ context.Context, msg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, msg)
	return nil
}

func (s *recordingSender) messages() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.msgs))
	copy(out, s.msgs)
	return out
}

func stateSnapshotOK(state *domain.HealthState, cardCount int, buildID string) bool {
	if state == nil || state.Snapshot == nil || state.Snapshot.CardCount == nil ||
		*state.Snapshot.CardCount != cardCount || state.LastAttempt == nil ||
		state.LastAttempt.Status != domain.SyncStatusOK {
		return false
	}
	if buildID == "" {
		return state.Snapshot.BuildID == nil
	}
	return state.Snapshot.BuildID != nil && *state.Snapshot.BuildID == buildID
}

func stateFailed(state *domain.HealthState, contains string) bool {
	return state != nil && state.LastAttempt != nil &&
		state.LastAttempt.Status == domain.SyncStatusFailed &&
		state.LastAttempt.Error != nil && strings.Contains(*state.LastAttempt.Error, contains)
}

func upstreamFromFixture(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/en-us/card-gallery/" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Header.Get("User-Agent") == "" {
			http.Error(w, "missing User-Agent", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func loadSampleFixture(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return body
}

func TestSyncer_Run_HappyPathAndDiffAlerts(t *testing.T) {
	body := loadSampleFixture(t)
	upstream := upstreamFromFixture(t, body)
	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}

	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Alert:  alert,
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	count, err := st.CountCards(context.Background())
	if err != nil || count != 8 {
		t.Fatalf("CountCards = (%d, %v), want 8", count, err)
	}

	if got, err := st.GetCardByRiftboundID(context.Background(), "ogn-011"); err != nil || got.Name != "Abandon" {
		t.Fatalf("ogn-011 = (%+v, %v)", got, err)
	}
	if alt, err := st.GetCardByRiftboundID(context.Background(), "ogn-066a"); err != nil || alt.Name != "Mystic Shot" {
		t.Fatalf("ogn-066a = (%+v, %v)", alt, err)
	}
	if set, err := st.GetSetByID(context.Background(), "UNL"); err != nil || set.CardCount != 3 {
		t.Fatalf("UNL set = (%+v, %v), want count 3", set, err)
	}
	if set, err := st.GetSetByID(context.Background(), "VEN"); err != nil || set.CardCount != 1 {
		t.Fatalf("VEN set = (%+v, %v), want count 1", set, err)
	}

	state, err := st.GetHealthState(context.Background())
	if err != nil || !stateSnapshotOK(state, 8, "fixture-build-id") {
		t.Fatalf("state = %+v (err=%v), want 8-card ok snapshot", state, err)
	}

	// First sync added 8 cards -> diff alert emitted.
	msgs := alert.messages()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "+8 added") {
		t.Fatalf("initial diff alerts = %v, want single '+8 added' alert", msgs)
	}

	// Second identical sync -> no diff alert.
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if got := len(alert.messages()); got != 1 {
		t.Fatalf("alerts after unchanged re-sync = %d, want 1", got)
	}
}

func TestSyncer_Run_FailsBelowMinCountPreservingSnapshot(t *testing.T) {
	upstream := upstreamFromFixture(t, loadSampleFixture(t))
	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}
	storetest.SeedSnapshot(t, st, []*domain.Card{storetest.SampleCard("old-card", "Old", "OLD", 1)}, []*domain.Set{storetest.SampleSet("OLD", "Old", 1)}, "old-build")

	syn := &scrape.Syncer{
		Store:    st,
		Client:   scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Alert:    alert,
		MinCount: 1000,
	}
	err := syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "only 8 cards parsed") {
		t.Fatalf("Run err = %v, want below-min-count", err)
	}
	state, _ := st.GetHealthState(context.Background())
	if !stateFailed(state, "only 8 cards parsed") {
		t.Fatalf("state = %+v, want failed", state)
	}
	if _, err := st.GetCardByRiftboundID(context.Background(), "old-card"); err != nil {
		t.Errorf("old card lost: %v", err)
	}
	if msgs := alert.messages(); len(msgs) != 1 || !strings.Contains(msgs[0], "riftapi sync failed") {
		t.Errorf("alerts = %v, want single failure alert", msgs)
	}
}

func TestSyncer_Run_ToleratesInvalidCardWhenCandidatePasses(t *testing.T) {
	body := string(loadSampleFixture(t))
	invalidBody := strings.Replace(body, `"label":"3"`, `"label":"not-a-number"`, 1)
	if invalidBody == body {
		t.Fatal("fixture did not contain expected stat label")
	}
	upstream := upstreamFromFixture(t, []byte(invalidBody))
	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}

	syn := &scrape.Syncer{
		Store:    st,
		Client:   scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Alert:    alert,
		MinCount: 7,
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if count, _ := st.CountCards(context.Background()); count != 7 {
		t.Fatalf("count = %d, want 7", count)
	}
}

func TestSyncer_Run_RejectsEmptyAndDuplicateViaStore(t *testing.T) {
	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}
	storetest.SeedSnapshot(t, st, []*domain.Card{storetest.SampleCard("old-card", "Old", "OLD", 1)}, []*domain.Set{storetest.SampleSet("OLD", "Old", 1)}, "old-build")

	// Empty candidate (single card made invalid).
	emptyHTML := []byte(`<html><body><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"page":{"blades":[{"cards":{"items":[{"id":"ogn-011-298","name":"Bad","set":{"value":{"id":"OGN","label":"Origins"}},"energy":{"value":{"id":"x","label":"x"}}}]}}]}}}}</script></body></html>`)
	upstreamEmpty := upstreamFromFixture(t, emptyHTML)
	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstreamEmpty.URL, UserAgent: "test"}),
		Alert:  alert,
	}
	err := syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "snapshot contains no cards") {
		t.Fatalf("empty candidate err = %v, want store rejection", err)
	}

	// Duplicate candidate with conflicting card data must still be rejected.
	dupBody := strings.Replace(string(loadSampleFixture(t)), `"id":"ogn-066a-298"`, `"id":"ogn-011-298"`, 1)
	upstreamDup := upstreamFromFixture(t, []byte(dupBody))
	syn.Client = scrape.NewClient(scrape.ClientConfig{BaseURL: upstreamDup.URL, UserAgent: "test"})
	err = syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "duplicate Riftbound ID") {
		t.Fatalf("duplicate candidate err = %v, want duplicate rejection", err)
	}

	if _, err := st.GetCardByRiftboundID(context.Background(), "old-card"); err != nil {
		t.Errorf("old snapshot lost: %v", err)
	}
}

func TestSyncer_Run_DeduplicatesIdenticalDuplicateCards(t *testing.T) {
	raw := string(loadSampleFixture(t))
	page, err := scrape.ParsePage([]byte(raw))
	if err != nil {
		t.Fatalf("ParsePage: %v", err)
	}
	firstCard := string(page.CardJSONs[0])
	dupBody := strings.Replace(raw, `"items":[`+firstCard, `"items":[`+firstCard+","+firstCard, 1)
	if dupBody == raw {
		t.Fatal("failed to inject identical duplicate card into fixture")
	}

	upstream := upstreamFromFixture(t, []byte(dupBody))
	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}

	syn := &scrape.Syncer{
		Store:    st,
		Client:   scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Alert:    alert,
		MinCount: 8,
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run with identical duplicate card failed: %v", err)
	}

	count, err := st.CountCards(context.Background())
	if err != nil || count != 8 {
		t.Fatalf("CountCards = (%d, %v), want 8", count, err)
	}
	if set, err := st.GetSetByID(context.Background(), "OGN"); err != nil || set.CardCount != 4 {
		t.Fatalf("OGN set = (%+v, %v), want count 4", set, err)
	}
	state, err := st.GetHealthState(context.Background())
	if err != nil || !stateSnapshotOK(state, 8, "fixture-build-id") {
		t.Fatalf("state = %+v (err=%v), want 8-card ok snapshot", state, err)
	}
}

func TestSyncer_Run_RejectsMissingRequiredCard(t *testing.T) {
	upstream := upstreamFromFixture(t, loadSampleFixture(t))
	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}
	syn := &scrape.Syncer{
		Store:    st,
		Client:   scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Alert:    alert,
		Required: []string{"ogn-required"},
	}
	err := syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "required card ogn-required missing") {
		t.Fatalf("Run err = %v, want required card error", err)
	}
}

func TestSyncer_Run_PublicationWriteFailurePreservesSnapshot(t *testing.T) {
	upstream := upstreamFromFixture(t, loadSampleFixture(t))
	st, path := storetest.NewStore(t)
	alert := &recordingSender{}
	storetest.SeedSnapshot(t, st, []*domain.Card{storetest.SampleCard("old-card", "Old", "OLD", 1)}, []*domain.Set{storetest.SampleSet("OLD", "Old", 1)}, "old-build")

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_sync_set BEFORE INSERT ON sets BEGIN SELECT RAISE(ABORT, 'forced publication failure'); END;`); err != nil {
		t.Fatal(err)
	}

	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Alert:  alert,
	}
	err = syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "forced publication failure") {
		t.Fatalf("Run err = %v, want trigger error", err)
	}
	if _, err := st.GetCardByRiftboundID(context.Background(), "old-card"); err != nil {
		t.Errorf("old snapshot lost: %v", err)
	}
}

func TestSyncer_Run_NoopSenderAndFetchError(t *testing.T) {
	upstream := upstreamFromFixture(t, loadSampleFixture(t))
	st, _ := storetest.NewStore(t)
	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Alert:  health.NoopSender{},
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run with NoopSender: %v", err)
	}

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(failSrv.Close)
	alert := &recordingSender{}
	syn.Client = scrape.NewClient(scrape.ClientConfig{BaseURL: failSrv.URL, UserAgent: "test", MaxRetries: 0})
	syn.Alert = alert
	if err := syn.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "fetch") {
		t.Fatalf("fetch failure err = %v, want fetch error", err)
	}
	if len(alert.messages()) != 1 {
		t.Fatalf("alerts = %d, want 1", len(alert.messages()))
	}
}
