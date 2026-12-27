package scrape_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/xalevagre7/riftapi/internal/scrape"
)

const fixturePath = "../../testdata/gallery/sample.html"

func pageWithJSON(jsonBody string) []byte {
	return []byte(`<html><body><div id="__next"><script id="__NEXT_DATA__" type="application/json">` +
		jsonBody + `</script></div></body></html>`)
}

func TestParsePage_Valid(t *testing.T) {
	html, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("reading fixture %s: %v", fixturePath, err)
	}

	page, err := scrape.ParsePage(html)
	if err != nil {
		t.Fatalf("ParsePage: %v", err)
	}
	if page.BuildID != "fixture-build-id" {
		t.Errorf("BuildID = %q, want fixture-build-id", page.BuildID)
	}
	if len(page.CollectorMaxBySet) != 3 {
		t.Errorf("CollectorMaxBySet has %d entries, want 3", len(page.CollectorMaxBySet))
	}
	if max := page.CollectorMaxBySet["OGN"]; max != 298 {
		t.Errorf("CollectorMaxBySet[OGN] = %d, want 298", max)
	}
	if max := page.CollectorMaxBySet["UNL"]; max != 219 {
		t.Errorf("CollectorMaxBySet[UNL] = %d, want 219", max)
	}
	if len(page.CardJSONs) != 8 {
		t.Fatalf("CardJSONs has %d entries, want 8", len(page.CardJSONs))
	}

	var card map[string]any
	if err := json.Unmarshal(page.CardJSONs[0], &card); err != nil {
		t.Fatalf("CardJSONs[0] invalid JSON: %v", err)
	}
	if card["name"] != "Abandon" {
		t.Errorf("CardJSONs[0].name = %v, want Abandon", card["name"])
	}
}

func TestParsePage_ResilientBladeDiscovery(t *testing.T) {
	tests := []struct {
		name string
		json string
	}{
		{
			name: "gallery at index 0",
			json: `{"buildId":"b0","props":{"pageProps":{"page":{"blades":[{"sets":{"items":[{"id":"OGN","collectorNumberMax":298}]},"cards":{"items":[{"id":"ogn-011-298","name":"Abandon"}]}}]}}}}`,
		},
		{
			name: "gallery at index 4",
			json: `{"buildId":"b4","props":{"pageProps":{"page":{"blades":[{},{"type":"hero"},{"type":"nav"},{"type":"filters"},{"sets":{"items":[{"id":"OGN","collectorNumberMax":298}]},"cards":{"items":[{"id":"ogn-011-298","name":"Abandon"}]}}]}}}}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			page, err := scrape.ParsePage(pageWithJSON(tc.json))
			if err != nil {
				t.Fatalf("ParsePage: %v", err)
			}
			if len(page.CardJSONs) != 1 {
				t.Fatalf("len(CardJSONs) = %d, want 1", len(page.CardJSONs))
			}
		})
	}
}

func TestParsePage_AmbiguousBladesFailLoudly(t *testing.T) {
	html := pageWithJSON(`{"props":{"pageProps":{"page":{"blades":[{"cards":{"items":[{"id":"a"}]}},{"cards":{"items":[{"id":"b"}]}}]}}}}`)
	_, err := scrape.ParsePage(html)
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("err = %v, want ambiguous gallery blade error", err)
	}
}

func TestParsePage_NoScriptTag(t *testing.T) {
	_, err := scrape.ParsePage([]byte(`<html><body>no next data here</body></html>`))
	if err == nil || !strings.Contains(err.Error(), "__NEXT_DATA__") {
		t.Errorf("error = %v, want __NEXT_DATA__", err)
	}
}

func TestParsePage_MalformedJSON(t *testing.T) {
	if _, err := scrape.ParsePage(pageWithJSON(`{not valid json}`)); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}

func TestParsePage_MissingCardsItems(t *testing.T) {
	html := pageWithJSON(`{"props":{"pageProps":{"page":{"blades":[{},{},{"sets":{"items":[{"id":"OGN","collectorNumberMax":298}]}}]}}}}`)
	_, err := scrape.ParsePage(html)
	if err == nil || !strings.Contains(err.Error(), "no cards") {
		t.Errorf("error = %v, want 'no cards'", err)
	}
}

func TestParsePage_ZeroCards(t *testing.T) {
	html := pageWithJSON(`{"props":{"pageProps":{"page":{"blades":[{},{},{"sets":{"items":[{"id":"OGN","collectorNumberMax":298}]},"cards":{"items":[]}}]}}}}`)
	_, err := scrape.ParsePage(html)
	if err == nil || !strings.Contains(err.Error(), "no cards") {
		t.Errorf("error = %v, want 'no cards'", err)
	}
}

func TestParsePage_NoBlades(t *testing.T) {
	html := pageWithJSON(`{"props":{"pageProps":{"page":{"blades":[]}}}}`)
	_, err := scrape.ParsePage(html)
	if err == nil || !strings.Contains(err.Error(), "no blades") {
		t.Errorf("error = %v, want 'no blades'", err)
	}
}

func TestParsePage_ScriptTagInCardField(t *testing.T) {
	html := pageWithJSON(`{"props":{"pageProps":{"page":{"blades":[{},{},{"sets":{"items":[{"id":"X","collectorNumberMax":1}]},"cards":{"items":[{"id":"x-001-001","name":"Test","text":{"richText":{"body":"<p></script>evil</p>"}}}]}}]}}}}`)
	if _, err := scrape.ParsePage(html); err == nil {
		t.Fatal("expected error when card text contains </script>")
	}
}

func TestParseNextData_Valid(t *testing.T) {
	body := []byte(`{"pageProps":{"page":{"blades":[{"type":"header"},{"sets":{"items":[{"id":"OGN","collectorNumberMax":298}]},"cards":{"items":[{"id":"ogn-011-298","name":"Abandon"}]}}]}}}`)
	page, err := scrape.ParseNextData(body, "build-xyz")
	if err != nil {
		t.Fatalf("ParseNextData: %v", err)
	}
	if page.BuildID != "build-xyz" {
		t.Errorf("BuildID = %q, want build-xyz", page.BuildID)
	}
	if len(page.CardJSONs) != 1 {
		t.Fatalf("len(CardJSONs) = %d, want 1", len(page.CardJSONs))
	}
	if got := page.CollectorMaxBySet["OGN"]; got != 298 {
		t.Errorf("CollectorMaxBySet[OGN] = %d, want 298", got)
	}
}

func TestClient_URL(t *testing.T) {
	t.Parallel()
	client := scrape.NewClient(scrape.ClientConfig{BaseURL: "https://example.com"})
	want := "https://example.com/en-us/card-gallery/"
	if got := client.URL(); got != want {
		t.Errorf("URL() = %q, want %q", got, want)
	}
	wantNext := "https://example.com/_next/data/abc-123/en-us/card-gallery.json"
	if got := client.NextDataURL("abc-123"); got != wantNext {
		t.Errorf("NextDataURL() = %q, want %q", got, wantNext)
	}
	if got := client.NextDataURL("   "); got != "" {
		t.Errorf("NextDataURL(blank) = %q, want empty", got)
	}
}
