package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xalevagre7/riftapi/internal/api"
	"github.com/xalevagre7/riftapi/internal/domain"
	"github.com/xalevagre7/riftapi/internal/store"
	"github.com/xalevagre7/riftapi/internal/store/storetest"
)

func seedCards(t *testing.T, buildID string) *store.Store {
	t.Helper()
	st, _ := storetest.NewStore(t)

	tagsFreljord := []string{"Freljord", "Noxus"}
	tagsIonia := []string{"Ionia"}
	tagsZaun := []string{"Zaun"}
	tagsShadow := []string{"Shadow Isles"}

	c1 := storetest.SampleCard("ogn-011", "Abandon", "OGN", 11)
	c1.Attributes = &domain.Attributes{Energy: storetest.IntPtr(3)}
	c1.Classification = domain.Classification{Type: "Spell", Rarity: "Common", Domain: []string{"Fury"}}
	c1.Text = domain.Text{Rich: "<p>[Reaction] rules</p>", Plain: "[Reaction] rules"}
	c1.Media.Artist = storetest.StrPtr("Artist A")
	c1.Tags = &tagsFreljord

	c2 := storetest.SampleCard("ogn-066", "Mystic Shot", "OGN", 66)
	c2.Attributes = &domain.Attributes{Energy: storetest.IntPtr(1)}
	c2.Classification = domain.Classification{Type: "Spell", Rarity: "Rare", Domain: []string{"Mind"}}
	c2.Text = domain.Text{Rich: "<p>Deal 2 damage rules</p>", Plain: "Deal 2 damage rules"}
	c2.Media.Artist = storetest.StrPtr("Artist B")
	c2.Tags = &tagsIonia

	c3 := storetest.SampleCard("ogn-066a", "Mystic Shot", "OGN", 66)
	c3.Attributes = &domain.Attributes{Energy: storetest.IntPtr(1)}
	c3.Classification = domain.Classification{Type: "Spell", Rarity: "Rare", Domain: []string{"Mind"}}
	c3.Text = domain.Text{Rich: "<p>Deal 2 damage rules</p>", Plain: "Deal 2 damage rules"}
	c3.Media.Artist = storetest.StrPtr("Artist B")
	c3.Tags = &tagsIonia
	c3.Metadata.AlternateArt = true

	c4 := storetest.SampleCard("unl-001", "Jinx, Loose Cannon", "UNL", 1)
	c4.Attributes = &domain.Attributes{Energy: storetest.IntPtr(4), Might: storetest.IntPtr(5), Power: storetest.IntPtr(2)}
	c4.Classification = domain.Classification{Type: "Unit", Rarity: "Epic", Domain: []string{"Chaos"}}
	c4.Text = domain.Text{Rich: "<p>[Assault 2] rules</p>", Plain: "[Assault 2] rules"}
	c4.Media.Artist = storetest.StrPtr("Artist C")
	c4.Tags = &tagsZaun
	c4.Metadata.CleanName = "jinx loose cannon"
	c4.Metadata.Overnumbered = true

	c5 := storetest.SampleCard("ven-001", "Vengeful Spirit", "VEN", 1)
	c5.Attributes = &domain.Attributes{Energy: storetest.IntPtr(2), Might: storetest.IntPtr(3), Power: storetest.IntPtr(1)}
	c5.Classification = domain.Classification{Type: "Unit", Rarity: "Uncommon", Domain: []string{"Fury"}}
	c5.Text = domain.Text{Rich: "<p>[Predict] rules</p>", Plain: "[Predict] rules"}
	c5.Media.Artist = storetest.StrPtr("Artist A")
	c5.Tags = &tagsShadow
	c5.Metadata.Signature = true

	cards := []*domain.Card{c1, c2, c3, c4, c5}
	sets := []*domain.Set{
		storetest.SampleSet("OGN", "Origins", 3),
		storetest.SampleSet("UNL", "Unleashed", 1),
		storetest.SampleSet("VEN", "Vendetta", 1),
	}
	storetest.SeedSnapshot(t, st, cards, sets, buildID)
	return st
}

func newTestServer(t *testing.T, st *store.Store, minCount int) *api.Server {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	return api.NewServerWithMinCardCount(st, minCount).WithLogger(quiet)
}

func doReq(t *testing.T, srv *api.Server, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)
	return rr
}

func do(t *testing.T, srv *api.Server, path string) *httptest.ResponseRecorder {
	return doReq(t, srv, http.MethodGet, path, nil)
}

type indexBody struct {
	Type   string   `json:"type"`
	Total  int      `json:"total"`
	Values []string `json:"values"`
}

func decodeIndex(t *testing.T, rr *httptest.ResponseRecorder) indexBody {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	var body indexBody
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

// --- Root & CORS -----------------------------------------------------------

func TestRoot_IncludesAttributionAndCORS(t *testing.T) {
	srv := newTestServer(t, seedCards(t, "b1"), 1)
	rr := do(t, srv, "/")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	var body map[string]any
	_ = json.NewDecoder(rr.Body).Decode(&body)
	if body["name"] != "riftapi" {
		t.Errorf("name = %v, want riftapi", body["name"])
	}
	if attr, _ := body["attribution"].(string); !strings.Contains(attr, "Legal Jibber Jabber") {
		t.Errorf("attribution = %q, missing Legal Jibber Jabber", attr)
	}
	if got := rr.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("CORS header = %q, want *", got)
	}
	preflight := doReq(t, srv, http.MethodOptions, "/health", nil)
	if preflight.Code != http.StatusNoContent {
		t.Errorf("OPTIONS status = %d, want 204", preflight.Code)
	}
}

// --- Health (race-free, no mutable global) ---------------------------------

func TestHealth_TriStateAndRedaction(t *testing.T) {
	t.Parallel()

	t.Run("ok 200", func(t *testing.T) {
		t.Parallel()
		st := seedCards(t, "build-ok")
		rr := do(t, newTestServer(t, st, 5), "/health")
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		var body map[string]any
		_ = json.NewDecoder(rr.Body).Decode(&body)
		if body["status"] != "ok" || body["degraded"] != false {
			t.Fatalf("health = %v, want ok/false", body)
		}
	})

	t.Run("degraded 200 on empty store", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.NewStore(t)
		rr := do(t, newTestServer(t, st, 1), "/health")
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		var body map[string]any
		_ = json.NewDecoder(rr.Body).Decode(&body)
		if body["status"] != "degraded" || body["degraded"] != true {
			t.Fatalf("health = %v, want degraded/true", body)
		}
	})

	t.Run("degraded 200 below threshold", func(t *testing.T) {
		t.Parallel()
		st := seedCards(t, "build-small")
		rr := do(t, newTestServer(t, st, 1000), "/health")
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		var body map[string]any
		_ = json.NewDecoder(rr.Body).Decode(&body)
		if body["status"] != "degraded" || body["degraded"] != true {
			t.Fatalf("health = %v, want degraded/true", body)
		}
	})

	t.Run("error 503 on failed sync preserves prior snapshot", func(t *testing.T) {
		t.Parallel()
		st := seedCards(t, "prior-build")
		if err := st.MarkSyncFailed(context.Background(), errors.New("upstream 503")); err != nil {
			t.Fatal(err)
		}
		rr := do(t, newTestServer(t, st, 1), "/health")
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rr.Code)
		}
		var body map[string]any
		_ = json.NewDecoder(rr.Body).Decode(&body)
		if body["status"] != "error" || body["degraded"] != false {
			t.Fatalf("health = %v, want error/false", body)
		}
		snap := body["snapshot"].(map[string]any)
		if snap["build_id"] != "prior-build" {
			t.Fatalf("snapshot = %v, want prior-build", snap)
		}
	})

	t.Run("error 503 redacts raw store error", func(t *testing.T) {
		t.Parallel()
		st, _ := storetest.NewStore(t)
		_ = st.Close()
		rr := do(t, newTestServer(t, st, 1), "/health")
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rr.Code)
		}
		if strings.Contains(rr.Body.String(), "database is closed") {
			t.Fatalf("leaked internal DB error: %s", rr.Body.String())
		}
	})
}

// --- Cards endpoints -------------------------------------------------------

func TestCards_NameEnvelopeAndLookupAndVariants(t *testing.T) {
	srv := newTestServer(t, seedCards(t, "b1"), 1)

	// Empty name search uses unified size=50 envelope.
	emptyRR := do(t, srv, "/cards/name?fuzzy=zzzzzz")
	if emptyRR.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", emptyRR.Code)
	}
	var env map[string]any
	_ = json.NewDecoder(emptyRR.Body).Decode(&env)
	if env["total"].(float64) != 0 || env["size"].(float64) != 50 || env["page"].(float64) != 1 || env["pages"].(float64) != 0 {
		t.Fatalf("empty envelope = %v, want total=0,page=1,size=50,pages=0", env)
	}

	// Exact name returns both Mystic Shot variants.
	exactRR := do(t, srv, "/cards/name?exact=Mystic%20Shot")
	var exactEnv struct {
		Total int `json:"total"`
	}
	_ = json.NewDecoder(exactRR.Body).Decode(&exactEnv)
	if exactEnv.Total != 2 {
		t.Fatalf("exact Mystic Shot total = %d, want 2", exactEnv.Total)
	}

	// /cards/riftbound/{id} returns valid JSON array.
	rbRR := do(t, srv, "/cards/riftbound/ogn-011")
	var arr []map[string]any
	if err := json.NewDecoder(rbRR.Body).Decode(&arr); err != nil || len(arr) != 1 || arr[0]["riftbound_id"] != "ogn-011" {
		t.Fatalf("riftbound lookup = (%v, %v)", arr, err)
	}
	missRR := do(t, srv, "/cards/riftbound/missing")
	if strings.TrimSpace(missRR.Body.String()) != "[]" {
		t.Fatalf("riftbound miss = %q, want []", missRR.Body.String())
	}

	// /cards/variants/{riftbound_id} groups by set_id + collector_number.
	varRR := do(t, srv, "/cards/variants/ogn-066a")
	if varRR.Code != http.StatusOK {
		t.Fatalf("variants status = %d, want 200 (body=%s)", varRR.Code, varRR.Body.String())
	}
	var varBody struct {
		RiftboundID     string           `json:"riftbound_id"`
		SetID           string           `json:"set_id"`
		CollectorNumber int              `json:"collector_number"`
		Total           int              `json:"total"`
		Items           []map[string]any `json:"items"`
	}
	if err := json.NewDecoder(varRR.Body).Decode(&varBody); err != nil {
		t.Fatalf("decode variants: %v", err)
	}
	if varBody.SetID != "OGN" || varBody.CollectorNumber != 66 || varBody.Total != 2 || len(varBody.Items) != 2 {
		t.Fatalf("variants = %+v, want OGN #66 with 2 items", varBody)
	}
	if missVar := do(t, srv, "/cards/variants/missing"); missVar.Code != http.StatusNotFound {
		t.Fatalf("missing variants status = %d, want 404", missVar.Code)
	}
}

func TestCards_ComposableFiltersAndSearchFTS5(t *testing.T) {
	srv := newTestServer(t, seedCards(t, "b1"), 1)

	rr := do(t, srv, "/cards?type=Unit&rarity=Epic&domain=Chaos&energy=4&might=5&power=2&tag=Zaun&overnumbered=true")
	if rr.Code != http.StatusOK {
		t.Fatalf("filtered status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	var body struct {
		Total int              `json:"total"`
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(rr.Body).Decode(&body)
	if body.Total != 1 || body.Items[0]["riftbound_id"] != "unl-001" {
		t.Fatalf("filtered = %+v, want unl-001", body)
	}

	// alternate_art and signature booleans.
	for _, tc := range []struct {
		query  string
		wantID string
	}{
		{"/cards?alternate_art=true", "ogn-066a"},
		{"/cards?signature=true", "ven-001"},
	} {
		r := do(t, srv, tc.query)
		var b struct {
			Total int              `json:"total"`
			Items []map[string]any `json:"items"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b.Total != 1 || b.Items[0]["riftbound_id"] != tc.wantID {
			t.Errorf("%s -> %+v, want %s", tc.query, b, tc.wantID)
		}
	}

	// Invalid filter params -> 400.
	for _, bad := range []string{"/cards?energy=abc", "/cards?might=x", "/cards?power=y", "/cards?alternate_art=maybe", "/cards?signature=nope", "/cards?overnumbered=nah"} {
		if r := do(t, srv, bad); r.Code != http.StatusBadRequest {
			t.Errorf("%s status = %d, want 400", bad, r.Code)
		}
	}

	// FTS5 search with safe punctuation handling & empty envelope.
	sRR := do(t, srv, "/cards/search?query=rules")
	var sBody struct {
		Total int `json:"total"`
		Size  int `json:"size"`
	}
	_ = json.NewDecoder(sRR.Body).Decode(&sBody)
	if sBody.Total != 5 || sBody.Size != 50 {
		t.Fatalf("search rules = %+v, want total=5, size=50", sBody)
	}

	pRR := do(t, srv, "/cards/search?query=!!!")
	if pRR.Code != http.StatusOK {
		t.Fatalf("punctuation search status = %d, want 200", pRR.Code)
	}
	_ = json.NewDecoder(pRR.Body).Decode(&sBody)
	if sBody.Total != 0 || sBody.Size != 50 {
		t.Fatalf("punctuation search = %+v, want total=0, size=50", sBody)
	}
}

func TestCards_ErrorRedactionOnClosedStore(t *testing.T) {
	st := seedCards(t, "b1")
	_ = st.Close()
	srv := newTestServer(t, st, 1)
	rr := do(t, srv, "/cards")
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "database is closed") {
		t.Fatalf("leaked raw DB error: %s", rr.Body.String())
	}
}

// --- ETag / Last-Modified / 304 Not Modified -------------------------------

func TestHTTP_ETagAndConditional304(t *testing.T) {
	st := seedCards(t, "build-etag-1")
	srv := newTestServer(t, st, 1)

	rr1 := do(t, srv, "/cards?set_id=OGN")
	if rr1.Code != http.StatusOK {
		t.Fatalf("first GET status = %d, want 200", rr1.Code)
	}
	etag := rr1.Header().Get("ETag")
	lastMod := rr1.Header().Get("Last-Modified")
	if etag == "" || lastMod == "" {
		t.Fatalf("missing cache headers: ETag=%q Last-Modified=%q", etag, lastMod)
	}

	rr304 := doReq(t, srv, http.MethodGet, "/cards?set_id=OGN", map[string]string{"If-None-Match": etag})
	if rr304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match status = %d, want 304", rr304.Code)
	}

	rrIMS := doReq(t, srv, http.MethodGet, "/cards?set_id=OGN", map[string]string{"If-Modified-Since": lastMod})
	if rrIMS.Code != http.StatusNotModified {
		t.Fatalf("If-Modified-Since status = %d, want 304", rrIMS.Code)
	}

	// Publishing a new snapshot invalidates the old ETag.
	storetest.SeedSnapshot(t, st, []*domain.Card{storetest.SampleCard("ogn-011", "Abandon", "OGN", 11)}, []*domain.Set{storetest.SampleSet("OGN", "Origins", 1)}, "build-etag-2")
	rrNew := doReq(t, srv, http.MethodGet, "/cards?set_id=OGN", map[string]string{"If-None-Match": etag})
	if rrNew.Code != http.StatusOK {
		t.Fatalf("stale ETag status = %d, want 200", rrNew.Code)
	}
	if rrNew.Header().Get("ETag") == etag {
		t.Fatal("ETag did not change after new snapshot")
	}

	// /cards/random must not set ETag or return 304.
	randRR := do(t, srv, "/cards/random")
	if randRR.Code != http.StatusOK || randRR.Header().Get("ETag") != "" {
		t.Fatalf("/cards/random should not emit ETag: status=%d etag=%q", randRR.Code, randRR.Header().Get("ETag"))
	}
}

// --- Index & Sets ----------------------------------------------------------

func TestIndex_AllIncludingKeywords(t *testing.T) {
	srv := newTestServer(t, seedCards(t, "b1"), 1)

	kw := decodeIndex(t, do(t, srv, "/index/keywords"))
	if kw.Type != "keywords" || !slices.Equal(kw.Values, []string{"Assault 2", "Predict", "Reaction"}) {
		t.Fatalf("/index/keywords = %+v", kw)
	}
	if types := decodeIndex(t, do(t, srv, "/index/types")); !slices.Equal(types.Values, []string{"Spell", "Unit"}) {
		t.Fatalf("/index/types = %+v", types)
	}
	if domains := decodeIndex(t, do(t, srv, "/index/domains")); !slices.Equal(domains.Values, []string{"Chaos", "Fury", "Mind"}) {
		t.Fatalf("/index/domains = %+v", domains)
	}
	if names := decodeIndex(t, do(t, srv, "/index/card-names")); names.Total != 4 {
		t.Fatalf("/index/card-names = %+v, want 4 distinct names", names)
	}
}

func TestSetsAndUnsupportedRoutes(t *testing.T) {
	srv := newTestServer(t, seedCards(t, "b1"), 1)
	rr := do(t, srv, "/sets")
	var env struct {
		Total int              `json:"total"`
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(rr.Body).Decode(&env)
	if env.Total != 3 || env.Items[0]["set_id"] != "OGN" {
		t.Fatalf("/sets = %+v", env)
	}
	if do(t, srv, "/sets/set-id/ogn").Code != http.StatusOK {
		t.Error("/sets/set-id/ogn failed")
	}
	for _, p := range []string{"/cards/tcgplayer/1", "/sets/uuid", "/sets/tcgplayer/1", "/sets/cardmarket/1"} {
		if r := do(t, srv, p); r.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404", p, r.Code)
		}
	}
}

func TestCards_UpdatedSinceAndMetadataUpdatedOnProjection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updated-since.db")
	st := storetest.OpenStore(t, path)

	c1 := storetest.SampleCard("ogn-001", "Zebra", "OGN", 1)
	c1.Classification = domain.Classification{Type: "Unit", Rarity: "Rare", Domain: []string{"Fury"}}
	c1.Text = domain.Text{Rich: "<p>alpha rules</p>", Plain: "alpha rules"}
	c2 := storetest.SampleCard("ogn-002", "Alpha", "OGN", 2)
	c2.Classification = domain.Classification{Type: "Unit", Rarity: "Rare", Domain: []string{"Fury"}}
	c2.Text = domain.Text{Rich: "<p>alpha rules</p>", Plain: "alpha rules"}
	c2a := storetest.SampleCard("ogn-002a", "Alpha", "OGN", 2)
	c2a.Classification = domain.Classification{Type: "Unit", Rarity: "Rare", Domain: []string{"Fury"}}
	c2a.Text = domain.Text{Rich: "<p>alpha rules</p>", Plain: "alpha rules"}
	c2a.Metadata.AlternateArt = true
	c3 := storetest.SampleCard("unl-001", "Middle", "UNL", 1)
	c3.Classification = domain.Classification{Type: "Spell", Rarity: "Common", Domain: []string{"Mind"}}
	c3.Text = domain.Text{Rich: "<p>alpha rules</p>", Plain: "alpha rules"}
	c4 := storetest.SampleCard("ven-001", "Legacy", "VEN", 1)
	c4.Text = domain.Text{Rich: "<p>alpha rules</p>", Plain: "alpha rules"}

	storetest.SeedSnapshot(t, st, []*domain.Card{c1, c2, c2a, c3, c4}, []*domain.Set{
		storetest.SampleSet("OGN", "Origins", 3),
		storetest.SampleSet("UNL", "Unleashed", 1),
		storetest.SampleSet("VEN", "Vendetta", 1),
	}, "b1")

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	for id, ts := range map[string]any{
		"ogn-001":  "2026-05-01T12:00:00Z", // newer, name Zebra
		"ogn-002":  "2026-05-03T10:00:00Z", // tied newest, name Alpha
		"ogn-002a": "2026-05-03T10:00:00Z", // tied newest, name Alpha (tie-break riftbound_id)
		"unl-001":  "2026-05-02T08:00:00Z", // middle date, name Middle
		"ven-001":  nil,                    // pre-004 NULL timestamp
	} {
		if _, err := db.Exec(`UPDATE cards SET updated_at = ? WHERE riftbound_id = ?`, ts, id); err != nil {
			t.Fatalf("set updated_at for %s: %v", id, err)
		}
	}

	srv := newTestServer(t, st, 1)

	// Invalid updated_since -> 400.
	for _, bad := range []string{
		"/cards?updated_since=not-a-date",
		"/cards?updated_since=2026-02-30",
		"/cards?updated_since=2026-05-01%2012:00:00",
	} {
		if r := do(t, srv, bad); r.Code != http.StatusBadRequest {
			t.Errorf("%s status = %d, want 400 (body=%s)", bad, r.Code, r.Body.String())
		}
	}

	// YYYY-MM-DD interpreted as T00:00:00Z, excludes NULL, default sort updated_at DESC, name ASC.
	dateRR := do(t, srv, "/cards?updated_since=2026-05-01")
	if dateRR.Code != http.StatusOK {
		t.Fatalf("YYYY-MM-DD status = %d, want 200 (body=%s)", dateRR.Code, dateRR.Body.String())
	}
	var env struct {
		Total int           `json:"total"`
		Pages int           `json:"pages"`
		Items []domain.Card `json:"items"`
	}
	if err := json.NewDecoder(dateRR.Body).Decode(&env); err != nil {
		t.Fatalf("decode /cards?updated_since=2026-05-01: %v", err)
	}
	if env.Total != 4 {
		t.Fatalf("total = %d, want 4 (NULL row excluded)", env.Total)
	}
	gotIDs := []string{env.Items[0].RiftboundID, env.Items[1].RiftboundID, env.Items[2].RiftboundID, env.Items[3].RiftboundID}
	wantIDs := []string{"ogn-002", "ogn-002a", "unl-001", "ogn-001"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("default order = %v, want %v", gotIDs, wantIDs)
	}
	if env.Items[0].Metadata.UpdatedOn == nil || *env.Items[0].Metadata.UpdatedOn != "2026-05-03T10:00:00Z" {
		t.Fatalf("projected updated_on = %v, want 2026-05-03T10:00:00Z", env.Items[0].Metadata.UpdatedOn)
	}

	// RFC3339 with timezone offset is normalized to UTC (14:00+02:00 == 12:00Z).
	tzRR := do(t, srv, "/cards?updated_since=2026-05-01T14:00:00%2B02:00")
	if tzRR.Code != http.StatusOK {
		t.Fatalf("RFC3339 offset status = %d, want 200 (body=%s)", tzRR.Code, tzRR.Body.String())
	}
	_ = json.NewDecoder(tzRR.Body).Decode(&env)
	if env.Total != 4 {
		t.Fatalf("RFC3339 offset total = %d, want 4", env.Total)
	}

	// Composed with filters, explicit sort, and pagination.
	compRR := do(t, srv, "/cards?updated_since=2026-05-01T00:00:00Z&set_id=OGN&type=Unit&rarity=Rare&domain=Fury&sort=name&page=1&size=2")
	if compRR.Code != http.StatusOK {
		t.Fatalf("composed status = %d, want 200 (body=%s)", compRR.Code, compRR.Body.String())
	}
	_ = json.NewDecoder(compRR.Body).Decode(&env)
	if env.Total != 3 || env.Pages != 2 || len(env.Items) != 2 {
		t.Fatalf("composed envelope = total:%d pages:%d len:%d, want 3/2/2", env.Total, env.Pages, len(env.Items))
	}
	if env.Items[0].RiftboundID != "ogn-002" || env.Items[1].RiftboundID != "ogn-002a" {
		t.Fatalf("composed sorted items = [%s, %s], want [ogn-002, ogn-002a]", env.Items[0].RiftboundID, env.Items[1].RiftboundID)
	}

	// Verify metadata.updated_on projection across every card read endpoint.
	assertUpdatedOn := func(endpoint string, card domain.Card, want *string) {
		t.Helper()
		if want == nil {
			if card.Metadata.UpdatedOn != nil {
				t.Errorf("%s updated_on = %q, want nil", endpoint, *card.Metadata.UpdatedOn)
			}
			return
		}
		if card.Metadata.UpdatedOn == nil || *card.Metadata.UpdatedOn != *want {
			t.Errorf("%s updated_on = %v, want %q", endpoint, card.Metadata.UpdatedOn, *want)
		}
	}

	wantOGN1 := "2026-05-01T12:00:00Z"
	wantOGN2 := "2026-05-03T10:00:00Z"

	var single domain.Card
	_ = json.NewDecoder(do(t, srv, "/cards/ogn-001").Body).Decode(&single)
	assertUpdatedOn("/cards/ogn-001", single, &wantOGN1)

	single = domain.Card{}
	_ = json.NewDecoder(do(t, srv, "/cards/ven-001").Body).Decode(&single)
	assertUpdatedOn("/cards/ven-001", single, nil)

	var rbArr []domain.Card
	_ = json.NewDecoder(do(t, srv, "/cards/riftbound/ogn-001").Body).Decode(&rbArr)
	if len(rbArr) != 1 {
		t.Fatalf("/cards/riftbound/ogn-001 len = %d, want 1", len(rbArr))
	}
	assertUpdatedOn("/cards/riftbound/ogn-001", rbArr[0], &wantOGN1)

	var envResp struct {
		Items []domain.Card `json:"items"`
	}
	_ = json.NewDecoder(do(t, srv, "/cards/search?query=alpha&set_id=UNL").Body).Decode(&envResp)
	if len(envResp.Items) != 1 {
		t.Fatalf("/cards/search len = %d, want 1", len(envResp.Items))
	}
	wantUNL := "2026-05-02T08:00:00Z"
	assertUpdatedOn("/cards/search", envResp.Items[0], &wantUNL)

	envResp.Items = nil
	_ = json.NewDecoder(do(t, srv, "/cards/name?exact=Legacy").Body).Decode(&envResp)
	if len(envResp.Items) != 1 {
		t.Fatalf("/cards/name?exact=Legacy len = %d, want 1", len(envResp.Items))
	}
	assertUpdatedOn("/cards/name?exact=Legacy", envResp.Items[0], nil)

	envResp.Items = nil
	_ = json.NewDecoder(do(t, srv, "/cards/name?fuzzy=Zebra").Body).Decode(&envResp)
	if len(envResp.Items) != 1 {
		t.Fatalf("/cards/name?fuzzy=Zebra len = %d, want 1", len(envResp.Items))
	}
	assertUpdatedOn("/cards/name?fuzzy=Zebra", envResp.Items[0], &wantOGN1)

	envResp.Items = nil
	_ = json.NewDecoder(do(t, srv, "/cards/variants/ogn-002").Body).Decode(&envResp)
	if len(envResp.Items) != 2 {
		t.Fatalf("/cards/variants/ogn-002 len = %d, want 2", len(envResp.Items))
	}
	assertUpdatedOn("/cards/variants/ogn-002[0]", envResp.Items[0], &wantOGN2)
	assertUpdatedOn("/cards/variants/ogn-002[1]", envResp.Items[1], &wantOGN2)

	// /cards/random returns RFC3339 updated_on for non-NULL rows and nil for ven-001.
	var randCard domain.Card
	_ = json.NewDecoder(do(t, srv, "/cards/random").Body).Decode(&randCard)
	if randCard.RiftboundID == "ven-001" {
		assertUpdatedOn("/cards/random(ven-001)", randCard, nil)
	} else {
		if randCard.Metadata.UpdatedOn == nil {
			t.Errorf("/cards/random(%s) updated_on = nil, want RFC3339", randCard.RiftboundID)
		} else if _, err := time.Parse(time.RFC3339, *randCard.Metadata.UpdatedOn); err != nil {
			t.Errorf("/cards/random(%s) updated_on = %q not RFC3339: %v", randCard.RiftboundID, *randCard.Metadata.UpdatedOn, err)
		}
	}
}

func TestCards_FirstSeenSinceAndMetadataFirstSeenOnProjection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "first-seen-since.db")
	st := storetest.OpenStore(t, path)

	c1 := storetest.SampleCard("ogn-001", "Zebra", "OGN", 1)
	c2 := storetest.SampleCard("ogn-002", "Alpha", "OGN", 2)
	c3 := storetest.SampleCard("unl-001", "Middle", "UNL", 1)
	c4 := storetest.SampleCard("ven-001", "Baseline", "VEN", 1)
	storetest.SeedSnapshot(t, st, []*domain.Card{c1, c2, c3, c4}, []*domain.Set{
		storetest.SampleSet("OGN", "Origins", 2),
		storetest.SampleSet("UNL", "Unleashed", 1),
		storetest.SampleSet("VEN", "Vendetta", 1),
	}, "b1")

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer func() { _ = db.Close() }()
	for id, ts := range map[string]any{
		"ogn-001": "2026-06-01T12:00:00Z",
		"ogn-002": "2026-06-03T10:00:00Z",
		"unl-001": "2026-06-02T08:00:00Z",
		"ven-001": nil, // baseline pre-005 card (edited later, never first-seen recently)
	} {
		if _, err := db.Exec(`UPDATE cards SET first_seen_at = ?, updated_at = '2026-06-05T00:00:00Z' WHERE riftbound_id = ?`, ts, id); err != nil {
			t.Fatalf("set timestamps for %s: %v", id, err)
		}
	}

	srv := newTestServer(t, st, 1)

	if r := do(t, srv, "/cards?first_seen_since=not-a-date"); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid first_seen_since status = %d, want 400", r.Code)
	}

	rr := do(t, srv, "/cards?first_seen_since=2026-06-01")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	var env struct {
		Total int           `json:"total"`
		Items []domain.Card `json:"items"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Total != 3 {
		t.Fatalf("total = %d, want 3 (baseline ven-001 excluded even though updated_at is recent)", env.Total)
	}
	gotIDs := []string{env.Items[0].RiftboundID, env.Items[1].RiftboundID, env.Items[2].RiftboundID}
	wantIDs := []string{"ogn-002", "unl-001", "ogn-001"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("first_seen_since default order = %v, want %v", gotIDs, wantIDs)
	}
	if env.Items[0].Metadata.FirstSeenOn == nil || *env.Items[0].Metadata.FirstSeenOn != "2026-06-03T10:00:00Z" {
		t.Fatalf("projected first_seen_on = %v, want 2026-06-03T10:00:00Z", env.Items[0].Metadata.FirstSeenOn)
	}
	if env.Items[0].Metadata.UpdatedOn == nil || *env.Items[0].Metadata.UpdatedOn != "2026-06-05T00:00:00Z" {
		t.Fatalf("projected updated_on = %v, want 2026-06-05T00:00:00Z", env.Items[0].Metadata.UpdatedOn)
	}

	// Single-card lookup projects first_seen_on=nil for baseline card even when updated_on is set.
	var baseline domain.Card
	if err := json.NewDecoder(do(t, srv, "/cards/ven-001").Body).Decode(&baseline); err != nil {
		t.Fatalf("decode /cards/ven-001: %v", err)
	}
	if baseline.Metadata.FirstSeenOn != nil {
		t.Errorf("baseline first_seen_on = %q, want nil", *baseline.Metadata.FirstSeenOn)
	}
	if baseline.Metadata.UpdatedOn == nil || *baseline.Metadata.UpdatedOn != "2026-06-05T00:00:00Z" {
		t.Errorf("baseline updated_on = %v, want 2026-06-05T00:00:00Z", baseline.Metadata.UpdatedOn)
	}
}
