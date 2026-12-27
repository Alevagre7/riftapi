package scrape

import (
	"encoding/json"
	"fmt"
	"regexp"
)

// Page is the parsed result of a gallery HTML page.
type Page struct {
	// BuildID is the top-level Next.js build identifier from __NEXT_DATA__.
	BuildID string
	// CollectorMaxBySet maps a set_id (e.g. "OGN") to the set's
	// collectorNumberMax (e.g. 298).
	CollectorMaxBySet map[string]int
	// CardJSONs is the raw JSON of each card, in upstream order.
	CardJSONs []json.RawMessage
}

var nextDataRe = regexp.MustCompile(
	`(?is)<script\b[^>]*\bid\s*=\s*["']__NEXT_DATA__["'][^>]*>(.*?)</script\s*>`,
)

type galleryBlade struct {
	Sets *struct {
		Items []struct {
			ID                 string `json:"id"`
			CollectorNumberMax int    `json:"collectorNumberMax"`
		} `json:"items"`
	} `json:"sets"`
	Cards *struct {
		Items []json.RawMessage `json:"items"`
	} `json:"cards"`
}

// ParsePage extracts the __NEXT_DATA__ JSON from the gallery HTML and locates
// the gallery blade dynamically instead of assuming a hardcoded blades index.
//
// Returns an error when:
//   - the __NEXT_DATA__ script tag is missing,
//   - the embedded JSON is malformed,
//   - no blade contains non-empty cards.items (or multiple blades match ambiguously).
func ParsePage(html []byte) (*Page, error) {
	match := nextDataRe.FindSubmatch(html)
	if match == nil {
		return nil, fmt.Errorf("__NEXT_DATA__ script tag not found")
	}

	var outer struct {
		BuildID string `json:"buildId"`
		Props   struct {
			PageProps struct {
				Page struct {
					Blades []json.RawMessage `json:"blades"`
				} `json:"page"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal(match[1], &outer); err != nil {
		return nil, fmt.Errorf("decoding __NEXT_DATA__ JSON: %w", err)
	}
	return parseBlades(outer.BuildID, outer.Props.PageProps.Page.Blades)
}

// ParseNextData decodes the JSON payload returned by
// /_next/data/{buildID}/en-us/card-gallery.json and locates the gallery blade
// using the same rules as ParsePage.
func ParseNextData(data []byte, buildID string) (*Page, error) {
	var outer struct {
		PageProps struct {
			Page struct {
				Blades []json.RawMessage `json:"blades"`
			} `json:"page"`
		} `json:"pageProps"`
	}
	if err := json.Unmarshal(data, &outer); err != nil {
		return nil, fmt.Errorf("decoding _next/data JSON: %w", err)
	}
	return parseBlades(buildID, outer.PageProps.Page.Blades)
}

func parseBlades(buildID string, blades []json.RawMessage) (*Page, error) {
	if len(blades) == 0 {
		return nil, fmt.Errorf("gallery page contains no blades")
	}

	var (
		matched      *galleryBlade
		matchedIndex = -1
		matches      int
	)
	for i, rawBlade := range blades {
		var candidate galleryBlade
		if err := json.Unmarshal(rawBlade, &candidate); err != nil {
			continue
		}
		if candidate.Cards != nil && len(candidate.Cards.Items) > 0 {
			matches++
			if matches == 1 {
				b := candidate
				matched = &b
				matchedIndex = i
			}
		}
	}

	if matches == 0 {
		return nil, fmt.Errorf("gallery blade contains no cards (checked %d blades)", len(blades))
	}
	if matches > 1 {
		return nil, fmt.Errorf("ambiguous gallery page: found %d blades with cards (first at index %d)", matches, matchedIndex)
	}

	page := &Page{
		BuildID:           buildID,
		CardJSONs:         matched.Cards.Items,
		CollectorMaxBySet: make(map[string]int),
	}
	if matched.Sets != nil {
		page.CollectorMaxBySet = make(map[string]int, len(matched.Sets.Items))
		for _, s := range matched.Sets.Items {
			page.CollectorMaxBySet[s.ID] = s.CollectorNumberMax
		}
	}
	return page, nil
}
