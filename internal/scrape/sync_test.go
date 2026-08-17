package scrape_test

import (
	"context"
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
	"github.com/xalevagre7/riftapi/internal/store"
)

// --- helpers ---------------------------------------------------------------

// newTestStore returns a Store backed by a fresh SQLite file in a
// per-test temp directory. Mirrors the helper in
// internal/store/store_test.go but kept local so the two test
// packages don't share scaffolding.
func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(context.Background(), filepath.Join(dir, "riftapi.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// recordingSender captures every message it is asked to send so tests
// can assert that the right alert fired (or didn't).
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

// upstreamFromFixture serves a saved gallery HTML page at /en-us/card-gallery/.
// The path is what NewClient constructs when BaseURL points at the
// httptest server.
func upstreamFromFixture(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/en-us/card-gallery/" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		ua := r.Header.Get("User-Agent")
		if ua == "" {
			http.Error(w, "missing User-Agent", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// --- happy path -----------------------------------------------------------

func TestSyncer_Run_HappyPath(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	upstream := upstreamFromFixture(t, body)
	st := newTestStore(t)
	alert := &recordingSender{}

	syn := &scrape.Syncer{
		Store:   st,
		Client:  scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", Timeout: 0, MaxRetries: 0}),
		Alert:   alert,
		BuildID: "test-build",
		// No MinCount / Required: the fixture has 2 cards; we want
		// the run to pass on the hard non-empty check, not on a threshold
		// that would only pass against the live upstream.
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// 1. Cards were written.
	repo := st.Cards()
	count, err := repo.Count(context.Background())
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if count != 2 {
		t.Errorf("Count = %d, want 2", count)
	}

	// 2. A known card from the fixture is findable.
	got, err := repo.GetByRiftboundID(context.Background(), "ogn-011")
	if err != nil {
		t.Fatalf("GetByRiftboundID(ogn-011): %v", err)
	}
	if got.Name != "Abandon" {
		t.Errorf("Name = %q, want Abandon", got.Name)
	}
	if got.SetID != "OGN" {
		t.Errorf("SetID = %q, want OGN", got.SetID)
	}

	// 3. The alternate-art card in the fixture is also present.
	alt, err := repo.GetByRiftboundID(context.Background(), "ogn-066a")
	if err != nil {
		t.Fatalf("GetByRiftboundID(ogn-066a): %v", err)
	}
	if !strings.Contains(alt.Name, "Mystic Shot") {
		t.Errorf("alt.Name = %q, want one containing 'Mystic Shot'", alt.Name)
	}

	// 4. The published Snapshot and successful latest attempt have metadata.
	state, err := st.State().Get(context.Background())
	if err != nil {
		t.Fatalf("State.Get: %v", err)
	}
	if !stateSnapshotOK(state, 2, "test-build") {
		t.Fatalf("state = %+v, want successful two-card snapshot", state)
	}

	// 5. No alerts were sent on the success path.
	if msgs := alert.messages(); len(msgs) != 0 {
		t.Errorf("expected no alerts on success, got %v", msgs)
	}
}

// --- min count check ------------------------------------------------------

func TestSyncer_Run_FailsBelowMinCount(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	upstream := upstreamFromFixture(t, body)
	st := newTestStore(t)
	alert := &recordingSender{}
	if err := st.Cards().Upsert(context.Background(), store.CardRow{
		RiftboundID: "old-card", SetID: "OLD", Name: "Old", Payload: []byte(`{"name":"Old"}`),
	}); err != nil {
		t.Fatalf("seed old card: %v", err)
	}
	if err := st.Sets().Upsert(context.Background(), store.SetRow{
		SetID: "OLD", CardCount: 1, Payload: []byte(`{"set_id":"OLD"}`),
	}); err != nil {
		t.Fatalf("seed old set: %v", err)
	}

	syn := &scrape.Syncer{
		Store:    st,
		Client:   scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 0}),
		Alert:    alert,
		MinCount: 1000, // fixture only has 2 cards → must fail
	}
	err = syn.Run(context.Background())
	if err == nil {
		t.Fatalf("expected error for below-min-count, got nil")
	}
	if !strings.Contains(err.Error(), "only 2 cards parsed") {
		t.Errorf("error = %v, want one containing 'only 2 cards parsed'", err)
	}

	// The failed attempt is recorded separately from the preserved Snapshot.
	state, err := st.State().Get(context.Background())
	if err != nil {
		t.Fatalf("State.Get: %v", err)
	}
	if !stateFailed(state, "only 2 cards parsed") {
		t.Fatalf("state = %+v, want failed attempt", state)
	}
	if count, err := st.Cards().Count(context.Background()); err != nil || count != 1 {
		t.Errorf("card snapshot after failed sync = count %d, err %v; want old snapshot preserved", count, err)
	}
	if _, err := st.Cards().GetByRiftboundID(context.Background(), "old-card"); err != nil {
		t.Errorf("old card after failed sync: %v", err)
	}
	if _, err := st.Sets().GetByID(context.Background(), "OLD"); err != nil {
		t.Errorf("old set after failed sync: %v", err)
	}

	// Alert was sent.
	if msgs := alert.messages(); len(msgs) != 1 {
		t.Errorf("expected 1 alert, got %d: %v", len(msgs), msgs)
	} else if !strings.Contains(msgs[0], "riftapi sync failed") {
		t.Errorf("alert text = %q, want one mentioning 'riftapi sync failed'", msgs[0])
	}
}

func TestSyncer_Run_ToleratesInvalidCardWhenCandidatePasses(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	invalidBody := strings.Replace(string(body), `"label":"3"`, `"label":"not-a-number"`, 1)
	if invalidBody == string(body) {
		t.Fatal("test fixture did not contain the expected numeric stat label")
	}
	upstream := upstreamFromFixture(t, []byte(invalidBody))
	st := newTestStore(t)
	alert := &recordingSender{}
	if err := st.Cards().Upsert(context.Background(), store.CardRow{
		RiftboundID: "old-card", SetID: "OLD", Name: "Old", Payload: []byte(`{"name":"Old"}`),
	}); err != nil {
		t.Fatalf("seed old card: %v", err)
	}

	syn := &scrape.Syncer{
		Store:    st,
		Client:   scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 0}),
		Alert:    alert,
		MinCount: 1, // one valid card remains after the malformed card is skipped
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if count, err := st.Cards().Count(context.Background()); err != nil || count != 1 {
		t.Errorf("card snapshot after tolerated transform failure = count %d, err %v; want one valid card", count, err)
	}
	if _, err := st.Cards().GetByRiftboundID(context.Background(), "ogn-066a"); err != nil {
		t.Errorf("valid card after tolerated transform failure: %v", err)
	}
	if _, err := st.Cards().GetByRiftboundID(context.Background(), "old-card"); err == nil {
		t.Error("old card remains after successful replacement")
	}
	state, err := st.State().Get(context.Background())
	if err != nil {
		t.Fatalf("State.Get: %v", err)
	}
	if !stateSnapshotOK(state, 1, "") {
		t.Fatalf("state = %+v, want successful one-card candidate", state)
	}
	if msgs := alert.messages(); len(msgs) != 0 {
		t.Errorf("expected no alerts for tolerated transform failure, got %v", msgs)
	}
}

func TestSyncer_Run_RejectsEmptyCandidateWithoutReplacingSnapshot(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	emptyBody := strings.Replace(string(body), `"label":"3"`, `"label":"not-a-number"`, 1)
	beforeSecond := emptyBody
	emptyBody = strings.Replace(emptyBody, `"label":"1"`, `"label":"not-a-number"`, 1)
	if emptyBody == beforeSecond {
		t.Fatal("test fixture did not contain the second numeric stat label")
	}
	upstream := upstreamFromFixture(t, []byte(emptyBody))
	st := newTestStore(t)
	alert := &recordingSender{}
	if err := st.Cards().Upsert(context.Background(), store.CardRow{
		RiftboundID: "old-card", SetID: "OLD", Name: "Old", Payload: []byte(`{"name":"Old"}`),
	}); err != nil {
		t.Fatalf("seed old card: %v", err)
	}
	if err := st.Sets().Upsert(context.Background(), store.SetRow{
		SetID: "OLD", CardCount: 1, Payload: []byte(`{"set_id":"OLD"}`),
	}); err != nil {
		t.Fatalf("seed old set: %v", err)
	}

	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 0}),
		Alert:  alert,
	}
	err = syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "candidate contains no cards") {
		t.Fatalf("Run error = %v, want empty-candidate failure", err)
	}
	if count, err := st.Cards().Count(context.Background()); err != nil || count != 1 {
		t.Errorf("card snapshot after empty candidate = count %d, err %v; want old snapshot preserved", count, err)
	}
	if _, err := st.Cards().GetByRiftboundID(context.Background(), "old-card"); err != nil {
		t.Errorf("old card after empty candidate: %v", err)
	}
	if _, err := st.Sets().GetByID(context.Background(), "OLD"); err != nil {
		t.Fatalf("old set after empty candidate: %v", err)
	}
	state, err := st.State().Get(context.Background())
	if err != nil {
		t.Fatalf("State.Get: %v", err)
	}
	if !stateFailed(state, "candidate contains no cards") {
		t.Fatalf("state = %+v, want failed empty-candidate attempt", state)
	}
	if msgs := alert.messages(); len(msgs) != 1 {
		t.Errorf("expected one alert for empty candidate, got %d: %v", len(msgs), msgs)
	}
}

func TestSyncer_Run_RejectsMissingRequiredCardWithoutReplacingSnapshot(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	upstream := upstreamFromFixture(t, body)
	st := newTestStore(t)
	alert := &recordingSender{}
	if err := st.Cards().Upsert(context.Background(), store.CardRow{
		RiftboundID: "old-card", SetID: "OLD", Name: "Old", Payload: []byte(`{"name":"Old"}`),
	}); err != nil {
		t.Fatalf("seed old card: %v", err)
	}
	if err := st.Sets().Upsert(context.Background(), store.SetRow{
		SetID: "OLD", CardCount: 1, Payload: []byte(`{"set_id":"OLD"}`),
	}); err != nil {
		t.Fatalf("seed old set: %v", err)
	}

	syn := &scrape.Syncer{
		Store:    st,
		Client:   scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 0}),
		Alert:    alert,
		Required: []string{"ogn-required"},
	}
	err = syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "required card ogn-required missing") {
		t.Fatalf("Run error = %v, want missing-required-card failure", err)
	}
	if count, err := st.Cards().Count(context.Background()); err != nil || count != 1 {
		t.Errorf("card snapshot after missing required card = count %d, err %v; want old snapshot preserved", count, err)
	}
	if _, err := st.Cards().GetByRiftboundID(context.Background(), "old-card"); err != nil {
		t.Errorf("old card after missing required card: %v", err)
	}
	if _, err := st.Sets().GetByID(context.Background(), "OLD"); err != nil {
		t.Fatalf("old set after missing required card: %v", err)
	}
	state, err := st.State().Get(context.Background())
	if err != nil {
		t.Fatalf("State.Get: %v", err)
	}
	if !stateFailed(state, "required card ogn-required missing") {
		t.Fatalf("state = %+v, want failed missing-required-card attempt", state)
	}
	if msgs := alert.messages(); len(msgs) != 1 {
		t.Errorf("expected one alert for missing required card, got %d: %v", len(msgs), msgs)
	}
}

func TestSyncer_Run_RejectsDuplicateRiftboundIDWithoutReplacingSnapshot(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	duplicateBody := strings.Replace(string(body), `"id":"ogn-066a-298"`, `"id":"ogn-011-298"`, 1)
	if duplicateBody == string(body) {
		t.Fatal("test fixture did not contain the expected second card id")
	}
	upstream := upstreamFromFixture(t, []byte(duplicateBody))
	st := newTestStore(t)
	alert := &recordingSender{}
	if err := st.Cards().Upsert(context.Background(), store.CardRow{
		RiftboundID: "old-card", SetID: "OLD", Name: "Old", Payload: []byte(`{"name":"Old"}`),
	}); err != nil {
		t.Fatalf("seed old card: %v", err)
	}
	if err := st.Sets().Upsert(context.Background(), store.SetRow{
		SetID: "OLD", CardCount: 1, Payload: []byte(`{"set_id":"OLD"}`),
	}); err != nil {
		t.Fatalf("seed old set: %v", err)
	}

	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 0}),
		Alert:  alert,
	}
	err = syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "duplicate card id") {
		t.Fatalf("Run error = %v, want duplicate-Riftbound-ID failure", err)
	}
	if count, err := st.Cards().Count(context.Background()); err != nil || count != 1 {
		t.Errorf("card snapshot after duplicate candidate = count %d, err %v; want old snapshot preserved", count, err)
	}
	if _, err := st.Cards().GetByRiftboundID(context.Background(), "old-card"); err != nil {
		t.Errorf("old card after duplicate candidate: %v", err)
	}
	if _, err := st.Sets().GetByID(context.Background(), "OLD"); err != nil {
		t.Fatalf("old set after duplicate candidate: %v", err)
	}
	state, err := st.State().Get(context.Background())
	if err != nil {
		t.Fatalf("State.Get: %v", err)
	}
	if !stateFailed(state, "duplicate card id") {
		t.Fatalf("state = %+v, want failed duplicate attempt", state)
	}
	if msgs := alert.messages(); len(msgs) != 1 {
		t.Errorf("expected one alert for duplicate candidate, got %d: %v", len(msgs), msgs)
	}
}

// --- noop sender on success ----------------------------------------------

func TestSyncer_Run_NoopSenderDoesNothing(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	upstream := upstreamFromFixture(t, body)
	st := newTestStore(t)

	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 0}),
		Alert:  health.NoopSender{},
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// --- sets table ---------------------------------------------------------

func TestSyncer_Run_PopulatesSetsTable(t *testing.T) {
	// The sample.html fixture has 2 cards (Abandon and Mystic Shot),
	// both in the OGN set. After the syncer runs, the sets table
	// should have one row for OGN with card_count=2.
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gallery", "sample.html"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	upstream := upstreamFromFixture(t, body)
	st := newTestStore(t)

	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 0}),
		Alert:  &recordingSender{},
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	set, err := st.Sets().GetByID(context.Background(), "OGN")
	if err != nil {
		t.Fatalf("Sets.GetByID(OGN): %v", err)
	}
	if set.SetID != "OGN" {
		t.Errorf("SetID = %q, want OGN (the upstream's casing is preserved)", set.SetID)
	}
	if set.CardCount != 2 {
		t.Errorf("CardCount = %d, want 2 (both sample cards are in OGN)", set.CardCount)
	}
}

// --- fetch failure --------------------------------------------------------

func TestSyncer_Run_FailsOnFetchError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)

	st := newTestStore(t)
	alert := &recordingSender{}

	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 1}),
		Alert:  alert,
	}
	err := syn.Run(context.Background())
	if err == nil {
		t.Fatalf("expected error for 5xx fetch, got nil")
	}
	if !strings.Contains(err.Error(), "fetch") {
		t.Errorf("error = %v, want one mentioning 'fetch'", err)
	}
	state, _ := st.State().Get(context.Background())
	if !stateFailed(state, "fetch") {
		t.Errorf("state = %+v, want failed attempt", state)
	}
	if len(alert.messages()) != 1 {
		t.Errorf("expected 1 alert, got %d", len(alert.messages()))
	}
}

func TestSyncer_Run_PreservesCausalErrorWhenFailureRecordingFails(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)
	st := newTestStore(t)
	alert := &recordingSender{}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	syn := &scrape.Syncer{
		Store:  st,
		Client: scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test", MaxRetries: 0}),
		Alert:  alert,
	}
	err := syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "fetch") {
		t.Fatalf("error = %v, want original fetch error", err)
	}
	if len(alert.messages()) != 1 {
		t.Fatalf("alerts = %d, want one alert despite recording failure", len(alert.messages()))
	}
}
