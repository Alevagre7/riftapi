package scrape_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// fixtureWithReplacedCard replaces card at replaceIdx with a copy of card at
// sourceIdx inside sample.html, simulating Riot's upstream pagination bug where
// a card at a page boundary is duplicated and another card is dropped.
func fixtureWithReplacedCard(t *testing.T, sourceIdx, replaceIdx int) []byte {
	t.Helper()
	raw := string(loadSampleFixture(t))
	page, err := scrape.ParsePage([]byte(raw))
	if err != nil {
		t.Fatalf("ParsePage: %v", err)
	}
	src := string(page.CardJSONs[sourceIdx])
	dst := string(page.CardJSONs[replaceIdx])
	out := strings.Replace(raw, dst, src, 1)
	if out == raw {
		t.Fatalf("failed to replace card %d with card %d", replaceIdx, sourceIdx)
	}
	return []byte(out)
}

// nextDataFromHTML converts a sample HTML fixture into the equivalent
// /_next/data/{buildId}/en-us/card-gallery.json JSON body.
func nextDataFromHTML(t *testing.T, html []byte) []byte {
	t.Helper()
	s := string(html)
	start := strings.Index(s, `type="application/json">`)
	if start < 0 {
		t.Fatal("missing __NEXT_DATA__ script tag")
	}
	s = s[start+len(`type="application/json">`):]
	end := strings.Index(s, `</script>`)
	if end < 0 {
		t.Fatal("missing closing script tag")
	}
	var outer struct {
		Props json.RawMessage `json:"props"`
	}
	if err := json.Unmarshal([]byte(s[:end]), &outer); err != nil {
		t.Fatalf("unmarshal outer __NEXT_DATA__: %v", err)
	}
	return outer.Props
}

func TestSyncer_Run_RecoversDuplicateViaNextDataClean(t *testing.T) {
	cleanHTML := loadSampleFixture(t)
	dupHTML := fixtureWithReplacedCard(t, 0, 2) // duplicate ogn-011, drop ogn-066a
	cleanNextData := nextDataFromHTML(t, cleanHTML)

	var htmlCalls, nextDataCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/en-us/card-gallery/":
			htmlCalls.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write(dupHTML)
		case "/_next/data/fixture-build-id/en-us/card-gallery.json":
			nextDataCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cleanNextData)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	st, _ := storetest.NewStore(t)
	syn := &scrape.Syncer{
		Store:               st,
		Client:              scrape.NewClient(scrape.ClientConfig{BaseURL: srv.URL, UserAgent: "test"}),
		DuplicateRetries:    2,
		DuplicateRetryDelay: time.Millisecond,
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if htmlCalls.Load() != 1 || nextDataCalls.Load() != 1 {
		t.Fatalf("calls html=%d nextData=%d, want 1 and 1", htmlCalls.Load(), nextDataCalls.Load())
	}
	if count, _ := st.CountCards(context.Background()); count != 8 {
		t.Fatalf("CountCards = %d, want 8", count)
	}
	if _, err := st.GetCardByRiftboundID(context.Background(), "ogn-066a"); err != nil {
		t.Fatalf("dropped card ogn-066a was not recovered: %v", err)
	}
}

func TestSyncer_Run_RecoversDuplicateViaUnionWithNextData(t *testing.T) {
	// HTML drops card 2 (ogn-066a) by duplicating card 0 (ogn-011).
	// _next/data drops card 1 (ogn-066) by duplicating card 0 (ogn-011).
	// Neither render is clean on its own, but their conflict-free union recovers all 8 cards.
	dupHTML := fixtureWithReplacedCard(t, 0, 2)
	dupNextData := nextDataFromHTML(t, fixtureWithReplacedCard(t, 0, 1))

	var htmlCalls, nextDataCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/en-us/card-gallery/":
			htmlCalls.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write(dupHTML)
		case "/_next/data/fixture-build-id/en-us/card-gallery.json":
			nextDataCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(dupNextData)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	st, _ := storetest.NewStore(t)
	syn := &scrape.Syncer{
		Store:               st,
		Client:              scrape.NewClient(scrape.ClientConfig{BaseURL: srv.URL, UserAgent: "test"}),
		DuplicateRetries:    2,
		DuplicateRetryDelay: time.Millisecond,
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if htmlCalls.Load() != 1 || nextDataCalls.Load() != 1 {
		t.Fatalf("calls html=%d nextData=%d, want 1 and 1", htmlCalls.Load(), nextDataCalls.Load())
	}
	if count, _ := st.CountCards(context.Background()); count != 8 {
		t.Fatalf("CountCards = %d, want 8", count)
	}
	if set, err := st.GetSetByID(context.Background(), "OGN"); err != nil || set.CardCount != 4 {
		t.Fatalf("OGN set = (%+v, %v), want count 4", set, err)
	}
	for _, id := range []string{"ogn-011", "ogn-066", "ogn-066a"} {
		if _, err := st.GetCardByRiftboundID(context.Background(), id); err != nil {
			t.Errorf("card %s missing after union recovery: %v", id, err)
		}
	}
}

func TestSyncer_Run_RecoversDuplicateViaHTMLRetryWhenNextDataFails(t *testing.T) {
	cleanHTML := loadSampleFixture(t)
	dupHTML := fixtureWithReplacedCard(t, 0, 2)

	var htmlCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/en-us/card-gallery/":
			n := htmlCalls.Add(1)
			w.Header().Set("Content-Type", "text/html")
			if n == 1 {
				_, _ = w.Write(dupHTML)
			} else {
				_, _ = w.Write(cleanHTML)
			}
		default:
			http.NotFound(w, r) // _next/data 404 forces fallback to HTML retries
		}
	}))
	t.Cleanup(srv.Close)

	st, _ := storetest.NewStore(t)
	syn := &scrape.Syncer{
		Store:               st,
		Client:              scrape.NewClient(scrape.ClientConfig{BaseURL: srv.URL, UserAgent: "test"}),
		DuplicateRetries:    3,
		DuplicateRetryDelay: time.Millisecond,
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if htmlCalls.Load() != 2 {
		t.Fatalf("htmlCalls = %d, want 2", htmlCalls.Load())
	}
	if count, _ := st.CountCards(context.Background()); count != 8 {
		t.Fatalf("CountCards = %d, want 8", count)
	}
}

func TestSyncer_Run_RejectsUnrecoverableIdenticalDuplicatePreservingSnapshot(t *testing.T) {
	dupHTML := fixtureWithReplacedCard(t, 0, 2) // always drops ogn-066a

	var htmlCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/en-us/card-gallery/" {
			htmlCalls.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write(dupHTML)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}
	storetest.SeedSnapshot(t, st, []*domain.Card{storetest.SampleCard("ogn-066a", "Mystic Shot", "OGN", 66)}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 1)}, "old-build")

	syn := &scrape.Syncer{
		Store:               st,
		Client:              scrape.NewClient(scrape.ClientConfig{BaseURL: srv.URL, UserAgent: "test"}),
		Alert:               alert,
		DuplicateRetries:    2,
		DuplicateRetryDelay: time.Millisecond,
	}
	err := syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "duplicate Riftbound ID") {
		t.Fatalf("Run err = %v, want duplicate Riftbound ID failure", err)
	}
	if htmlCalls.Load() != 3 {
		t.Fatalf("htmlCalls = %d, want 3 (1 initial + 2 retries)", htmlCalls.Load())
	}
	if _, err := st.GetCardByRiftboundID(context.Background(), "ogn-066a"); err != nil {
		t.Errorf("prior complete snapshot was overwritten: %v", err)
	}
}

func TestSyncer_Run_DoesNotUnionConflictingCardsAcrossRenders(t *testing.T) {
	// HTML drops ogn-066a; _next/data drops ogn-066 AND modifies ogn-011's name.
	// Union must be rejected on conflict; with no clean retry, sync must fail.
	dupHTML := fixtureWithReplacedCard(t, 0, 2)
	modifiedHTML := strings.Replace(string(fixtureWithReplacedCard(t, 0, 1)), `"name":"Abandon"`, `"name":"Abandon Edited"`, 1)
	dupNextData := nextDataFromHTML(t, []byte(modifiedHTML))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/en-us/card-gallery/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write(dupHTML)
		case "/_next/data/fixture-build-id/en-us/card-gallery.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(dupNextData)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	st, _ := storetest.NewStore(t)
	syn := &scrape.Syncer{
		Store:               st,
		Client:              scrape.NewClient(scrape.ClientConfig{BaseURL: srv.URL, UserAgent: "test"}),
		DuplicateRetries:    1,
		DuplicateRetryDelay: time.Millisecond,
	}
	err := syn.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "duplicate Riftbound ID") {
		t.Fatalf("Run err = %v, want duplicate rejection when renders conflict", err)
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

type stubOverlay struct {
	cards []*domain.Card
	err   error
}

func (s *stubOverlay) FetchCards(_ context.Context) ([]*domain.Card, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.cards, nil
}

func TestSyncer_Run_OverlayMergesMissingCardsWithOfficialPrecedence(t *testing.T) {
	upstream := upstreamFromFixture(t, loadSampleFixture(t))
	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}

	officialDup := storetest.SampleCard("ogn-011", "Shadowed Official Name", "OGN", 11)
	officialDup.Metadata.Source = scrape.PiltoverSourceName
	spoiler := storetest.SampleCard("lgc-223", "Lux, Light of Demacia", "LGC", 223)
	spoiler.Metadata.Source = scrape.PiltoverSourceName
	missingPromo := storetest.SampleCard("ven-041a", "Riven, Shattered", "VEN", 41)
	missingPromo.Metadata.Source = scrape.PiltoverSourceName
	spoilerDup := storetest.SampleCard("LGC-223", "Lux Duplicate", "LGC", 223)
	spoilerDup.Metadata.Source = scrape.PiltoverSourceName

	syn := &scrape.Syncer{
		Store:   st,
		Client:  scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Overlay: &stubOverlay{cards: []*domain.Card{officialDup, spoiler, missingPromo, spoilerDup}},
		Alert:   alert,
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Official fixture has 8 cards + 2 new overlay cards (lgc-223, ven-041a) = 10.
	count, err := st.CountCards(context.Background())
	if err != nil || count != 10 {
		t.Fatalf("CountCards = (%d, %v), want 10", count, err)
	}

	// Official card must win over overlay duplicate and have no overlay source tag.
	officialRow, err := st.GetCardByRiftboundID(context.Background(), "ogn-011")
	if err != nil {
		t.Fatalf("GetCardByRiftboundID(ogn-011): %v", err)
	}
	if officialRow.Name != "Abandon" {
		t.Fatalf("ogn-011 Name = %q, want official 'Abandon'", officialRow.Name)
	}
	var officialCard domain.Card
	if err := json.Unmarshal(officialRow.Payload, &officialCard); err != nil {
		t.Fatalf("unmarshal ogn-011: %v", err)
	}
	if officialCard.Metadata.Source != "" {
		t.Fatalf("official card Metadata.Source = %q, want empty", officialCard.Metadata.Source)
	}

	// Overlay spoiler card is stored with source metadata and first_seen_on.
	spoilerRow, err := st.GetCardByRiftboundID(context.Background(), "lgc-223")
	if err != nil {
		t.Fatalf("GetCardByRiftboundID(lgc-223): %v", err)
	}
	var spoilerCard domain.Card
	if err := json.Unmarshal(spoilerRow.Payload, &spoilerCard); err != nil {
		t.Fatalf("unmarshal lgc-223: %v", err)
	}
	if spoilerCard.Metadata.Source != scrape.PiltoverSourceName {
		t.Fatalf("spoiler Metadata.Source = %q, want %q", spoilerCard.Metadata.Source, scrape.PiltoverSourceName)
	}
	if spoilerCard.Metadata.FirstSeenOn == nil {
		t.Fatalf("spoiler FirstSeenOn = nil, want timestamp")
	}

	// New LGC set created and existing VEN set count incremented (1 official + 1 promo = 2).
	if lgcSet, err := st.GetSetByID(context.Background(), "LGC"); err != nil || lgcSet.CardCount != 1 {
		t.Fatalf("LGC set = (%+v, %v), want count 1", lgcSet, err)
	}
	if venSet, err := st.GetSetByID(context.Background(), "VEN"); err != nil || venSet.CardCount != 2 {
		t.Fatalf("VEN set = (%+v, %v), want count 2", venSet, err)
	}
}

func TestSyncer_Run_OverlayHandoverToOfficialPreservesFirstSeen(t *testing.T) {
	body := loadSampleFixture(t)
	st, _ := storetest.NewStore(t)

	// Sync 1: official fixture does not have lgc-223, so overlay supplies it.
	// Simulate handover by seeding lgc-223 via overlay, then running again with
	// official gallery containing ogn-011 only vs overlay, and verify handover on
	// an ID that starts in overlay and later appears in official.
	// Build a fixture variant missing ogn-011 for run 1, then full fixture for run 2.
	var pageObj map[string]any
	startTag := `<script id="__NEXT_DATA__" type="application/json">`
	bodyStr := string(body)
	sIdx := strings.Index(bodyStr, startTag)
	eIdx := strings.Index(bodyStr[sIdx:], `</script>`)
	if err := json.Unmarshal([]byte(bodyStr[sIdx+len(startTag):sIdx+eIdx]), &pageObj); err != nil {
		t.Fatalf("parse fixture json: %v", err)
	}
	blades := pageObj["props"].(map[string]any)["pageProps"].(map[string]any)["page"].(map[string]any)["blades"].([]any)
	var trimmedItems []any
	for _, b := range blades {
		bm := b.(map[string]any)
		if cardsObj, ok := bm["cards"].(map[string]any); ok {
			for _, item := range cardsObj["items"].([]any) {
				if item.(map[string]any)["id"] == "ogn-011-298" {
					continue
				}
				trimmedItems = append(trimmedItems, item)
			}
			cardsObj["items"] = trimmedItems
		}
	}
	trimmedJSON, _ := json.Marshal(pageObj)
	bodyWithoutOgn011 := []byte(bodyStr[:sIdx+len(startTag)] + string(trimmedJSON) + bodyStr[sIdx+eIdx:])

	var serveFull atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if serveFull.Load() {
			_, _ = w.Write(body)
			return
		}
		_, _ = w.Write(bodyWithoutOgn011)
	}))
	t.Cleanup(srv.Close)

	overlayCard := storetest.SampleCard("ogn-011", "Abandon (Spoiler)", "OGN", 11)
	overlayCard.Metadata.Source = scrape.PiltoverSourceName
	syn := &scrape.Syncer{
		Store:   st,
		Client:  scrape.NewClient(scrape.ClientConfig{BaseURL: srv.URL, UserAgent: "test"}),
		Overlay: &stubOverlay{cards: []*domain.Card{overlayCard}},
	}

	// Run 1: ogn-011 comes from overlay.
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run 1: %v", err)
	}
	row1, err := st.GetCardByRiftboundID(context.Background(), "ogn-011")
	if err != nil {
		t.Fatalf("Run 1 lookup: %v", err)
	}
	var card1 domain.Card
	_ = json.Unmarshal(row1.Payload, &card1)
	if card1.Metadata.Source != scrape.PiltoverSourceName || card1.Metadata.FirstSeenOn == nil {
		t.Fatalf("Run 1 ogn-011 = %+v, want piltoverarchive source and FirstSeenOn", card1.Metadata)
	}
	firstSeen1 := *card1.Metadata.FirstSeenOn

	// Run 2: ogn-011 graduates to official playriftbound.com.
	serveFull.Store(true)
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run 2: %v", err)
	}
	row2, err := st.GetCardByRiftboundID(context.Background(), "ogn-011")
	if err != nil {
		t.Fatalf("Run 2 lookup: %v", err)
	}
	var card2 domain.Card
	_ = json.Unmarshal(row2.Payload, &card2)
	if card2.Name != "Abandon" {
		t.Fatalf("Run 2 Name = %q, want official 'Abandon'", card2.Name)
	}
	if card2.Metadata.Source != "" {
		t.Fatalf("Run 2 Metadata.Source = %q, want empty (official)", card2.Metadata.Source)
	}
	if card2.Metadata.FirstSeenOn == nil || *card2.Metadata.FirstSeenOn != firstSeen1 {
		t.Fatalf("Run 2 FirstSeenOn = %v, want preserved %q", card2.Metadata.FirstSeenOn, firstSeen1)
	}
}

func TestSyncer_Run_OverlayFailureDoesNotFailOfficialSync(t *testing.T) {
	upstream := upstreamFromFixture(t, loadSampleFixture(t))
	st, _ := storetest.NewStore(t)
	alert := &recordingSender{}

	syn := &scrape.Syncer{
		Store:   st,
		Client:  scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Overlay: &stubOverlay{err: errors.New("piltover 502")},
		Alert:   alert,
	}
	if err := syn.Run(context.Background()); err != nil {
		t.Fatalf("Run failed on overlay error: %v", err)
	}
	count, err := st.CountCards(context.Background())
	if err != nil || count != 8 {
		t.Fatalf("CountCards = (%d, %v), want 8 official cards", count, err)
	}
	var sawWarning bool
	for _, msg := range alert.messages() {
		if strings.Contains(msg, "overlay warning") && strings.Contains(msg, "piltover 502") {
			sawWarning = true
		}
	}
	if !sawWarning {
		t.Fatalf("expected overlay warning alert, got %v", alert.messages())
	}
}

func TestSyncer_Run_ThresholdsValidatedBeforeOverlay(t *testing.T) {
	upstream := upstreamFromFixture(t, loadSampleFixture(t))
	st, _ := storetest.NewStore(t)

	// Official fixture has 8 cards; MinCount=10 must still reject even with 5 overlay cards.
	extra := make([]*domain.Card, 0, 5)
	for i := 1; i <= 5; i++ {
		c := storetest.SampleCard("lgc-00"+string(rune('0'+i)), "Spoiler", "LGC", i)
		c.Metadata.Source = scrape.PiltoverSourceName
		extra = append(extra, c)
	}
	syn := &scrape.Syncer{
		Store:    st,
		Client:   scrape.NewClient(scrape.ClientConfig{BaseURL: upstream.URL, UserAgent: "test"}),
		Overlay:  &stubOverlay{cards: extra},
		MinCount: 10,
	}
	if err := syn.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "only 8 cards parsed") {
		t.Fatalf("Run err = %v, want MinCount rejection on official count", err)
	}
}
