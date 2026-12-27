package scrape_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xalevagre7/riftapi/internal/scrape"
)

func intPtr(v int) *int { return &v }

func wrapRSC(payload string) []byte {
	quoted, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return []byte(`<!doctype html><html><body><script>self.__next_f.push([1,` + string(quoted) + `])</script></body></html>`)
}

func TestParsePiltoverPage_ReassemblesSplitRSCChunks(t *testing.T) {
	rawJSON := `{"variants":[{"id":"v1","variantNumber":"LGC-223","rarity":"Rare","variantType":"Standard","variantTypes":["Standard"],"imageUrl":"https://cdn.piltoverarchive.com/temporary/lux.png","artist":"West Studio","set":{"id":"s1","name":"Legacy","prefix":"LGC"},"card":{"id":"c1","name":"Lux, Light of Demacia","types":["Legend"],"type":"Legend","description":"During a showdown, [Repeat][2][Rune].","energy":0,"might":0,"power":0,"tags":["Lux"],"colors":[{"name":"Order"},{"name":"Mind"}]}}],"pagination":{"total":1,"page":1,"limit":120,"totalPages":1,"hasNext":false}}`

	// Split the JSON across two consecutive self.__next_f.push calls to verify reassembly.
	mid := len(rawJSON) / 2
	part1, _ := json.Marshal(`51:["$","$Ld2",null,` + rawJSON[:mid])
	part2, _ := json.Marshal(rawJSON[mid:] + `]`)
	html := []byte(`<script>self.__next_f.push([1,` + string(part1) + `])</script><script>self.__next_f.push([1,` + string(part2) + `])</script>`)

	page, err := scrape.ParsePiltoverPage(html)
	if err != nil {
		t.Fatalf("ParsePiltoverPage: %v", err)
	}
	if len(page.Variants) != 1 {
		t.Fatalf("len(Variants) = %d, want 1", len(page.Variants))
	}
	if page.Variants[0].VariantNumber != "LGC-223" {
		t.Fatalf("VariantNumber = %q, want LGC-223", page.Variants[0].VariantNumber)
	}
	if page.Pagination.TotalPages != 1 || page.Pagination.Total != 1 {
		t.Fatalf("Pagination = %+v, want total=1 totalPages=1", page.Pagination)
	}
}

func TestParsePiltoverPage_Errors(t *testing.T) {
	if _, err := scrape.ParsePiltoverPage([]byte(`<html>no rsc</html>`)); err == nil {
		t.Fatal("expected error for missing RSC stream")
	}
	if _, err := scrape.ParsePiltoverPage(wrapRSC(`51:["$","div",null,{"foo":"bar"}]`)); err == nil {
		t.Fatal("expected error when variants block is missing")
	}
	if _, err := scrape.ParsePiltoverPage(wrapRSC(`{"variants":[],"pagination":{"total":0,"totalPages":1}}`)); err == nil {
		t.Fatal("expected error when variants list is empty")
	}
}

func TestTransformPiltoverVariant_EdgeCases(t *testing.T) {
	t.Run("spoiler legend overnumbered", func(t *testing.T) {
		card, err := scrape.TransformPiltoverVariant(scrape.PiltoverVariant{
			VariantNumber: "LGC-252",
			Rarity:        "Showcase",
			VariantType:   "Overnumbered",
			VariantTypes:  []string{"Overnumbered"},
			ImageURL:      "https://cdn.piltoverarchive.com/temporary/singed.png",
			Artist:        "Brice Cox",
			Set:           scrape.PiltoverSet{Name: "Legacy", Prefix: "lgc"},
			Card: scrape.PiltoverCardRef{
				Name:        "Singed, Mad Chemist",
				Types:       []string{"Legend"},
				Type:        "Legend",
				Description: "At the end of each turn -> Put a +1 [Might] counter.",
				Energy:      intPtr(0),
				Might:       intPtr(0),
				Power:       intPtr(0),
				Tags:        []string{"Singed"},
				Colors:      []scrape.PiltoverColor{{Name: "Fury"}, {Name: "Mind"}},
			},
		})
		if err != nil {
			t.Fatalf("TransformPiltoverVariant: %v", err)
		}
		if card.RiftboundID != "lgc-252" || card.CollectorNumber != 252 {
			t.Fatalf("id/num = (%q, %d), want (lgc-252, 252)", card.RiftboundID, card.CollectorNumber)
		}
		if card.Set.SetID != "LGC" || card.Set.Label != "Legacy" {
			t.Fatalf("set = %+v, want LGC/Legacy", card.Set)
		}
		if card.Attributes != nil {
			t.Fatalf("Legend attributes = %+v, want nil", card.Attributes)
		}
		if !card.Metadata.Overnumbered || card.Metadata.AlternateArt || card.Metadata.Signature {
			t.Fatalf("unexpected flags: %+v", card.Metadata)
		}
		if card.Metadata.Source != scrape.PiltoverSourceName {
			t.Fatalf("source = %q, want %q", card.Metadata.Source, scrape.PiltoverSourceName)
		}
		if card.Orientation != "portrait" {
			t.Fatalf("orientation = %q, want portrait", card.Orientation)
		}
	})

	t.Run("signed overnumbered normalizes asterisk to -star", func(t *testing.T) {
		card, err := scrape.TransformPiltoverVariant(scrape.PiltoverVariant{
			VariantNumber: "RAD-168*",
			Rarity:        "Showcase",
			VariantType:   "Overnumbered",
			VariantTypes:  []string{"Overnumbered", "Signed"},
			ImageURL:      "https://cdn.piltoverarchive.com/temporary/ekko.png",
			Set:           scrape.PiltoverSet{Name: "Radiance", Prefix: "RAD"},
			Card: scrape.PiltoverCardRef{
				Name:   "Ekko, Boy Who Shattered Time",
				Types:  []string{"Legend"},
				Type:   "Legend",
				Colors: []scrape.PiltoverColor{{Name: "Chaos"}, {Name: "Mind"}},
			},
		})
		if err != nil {
			t.Fatalf("TransformPiltoverVariant: %v", err)
		}
		if card.RiftboundID != "rad-168-star" || card.CollectorNumber != 168 {
			t.Fatalf("id/num = (%q, %d), want (rad-168-star, 168)", card.RiftboundID, card.CollectorNumber)
		}
		// Signed print is NOT the card-level Signature supertype.
		if card.Metadata.Signature {
			t.Fatalf("Signed overnumbered print should not set Metadata.Signature")
		}
		if !card.Metadata.Overnumbered {
			t.Fatalf("expected Overnumbered=true")
		}
	})

	t.Run("unit champion with stats, multi-type, and dash artist", func(t *testing.T) {
		card, err := scrape.TransformPiltoverVariant(scrape.PiltoverVariant{
			VariantNumber: "LGC-095",
			Rarity:        "Rare",
			VariantType:   "Standard",
			ImageURL:      "https://cdn.piltoverarchive.com/temporary/demolisher.png",
			Artist:        "-",
			Set:           scrape.PiltoverSet{Name: "Legacy", Prefix: "LGC"},
			Card: scrape.PiltoverCardRef{
				Name:        "Piltovan Demolisher",
				Types:       []string{"Unit", "Gear"},
				Type:        "Unit Gear",
				Super:       "Signature",
				Description: "[Deflect 3]",
				Energy:      intPtr(13),
				Might:       intPtr(13),
				Power:       intPtr(0),
				Tags:        []string{"Piltover"},
				Colors:      []scrape.PiltoverColor{{Name: "Mind"}},
			},
		})
		if err != nil {
			t.Fatalf("TransformPiltoverVariant: %v", err)
		}
		if card.Classification.Type != "Unit" {
			t.Fatalf("type = %q, want Unit", card.Classification.Type)
		}
		if !card.Metadata.Signature {
			t.Fatalf("expected Signature=true for super=Signature")
		}
		if card.Media.Artist != nil {
			t.Fatalf("artist = %v, want nil for '-'", *card.Media.Artist)
		}
		if card.Attributes == nil || *card.Attributes.Energy != 13 || *card.Attributes.Might != 13 || card.Attributes.Power != nil {
			t.Fatalf("attributes = %+v, want energy=13 might=13 power=nil", card.Attributes)
		}
	})

	t.Run("token gear and battlefield promo", func(t *testing.T) {
		token, err := scrape.TransformPiltoverVariant(scrape.PiltoverVariant{
			VariantNumber: "LGC-T06",
			Rarity:        "Common",
			VariantType:   "Standard",
			Set:           scrape.PiltoverSet{Name: "Legacy", Prefix: "LGC"},
			Card: scrape.PiltoverCardRef{
				Name:   "Scrap",
				Types:  []string{"Gear"},
				Super:  "Token",
				Energy: intPtr(0),
				Might:  intPtr(0),
				Power:  intPtr(0),
			},
		})
		if err != nil {
			t.Fatalf("token transform: %v", err)
		}
		if token.CollectorNumber != 6 || token.Attributes != nil {
			t.Fatalf("token = (num=%d, attrs=%+v), want (6, nil)", token.CollectorNumber, token.Attributes)
		}

		bf, err := scrape.TransformPiltoverVariant(scrape.PiltoverVariant{
			VariantNumber: "RAD-157-Prize",
			Rarity:        "Uncommon",
			VariantType:   "Promo",
			Set:           scrape.PiltoverSet{Name: "Radiance", Prefix: "RAD"},
			Card: scrape.PiltoverCardRef{
				Name:   "Bandle Scouts' Academy",
				Types:  []string{"Battlefield"},
				Energy: intPtr(0),
				Might:  intPtr(0),
				Power:  intPtr(0),
			},
		})
		if err != nil {
			t.Fatalf("battlefield transform: %v", err)
		}
		if bf.Orientation != "landscape" || bf.CollectorNumber != 157 || bf.Attributes != nil {
			t.Fatalf("bf = (orientation=%q, num=%d, attrs=%+v)", bf.Orientation, bf.CollectorNumber, bf.Attributes)
		}
	})
}

func TestPiltoverClient_FetchCards_PaginatesAllPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cards" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		pageParam := r.URL.Query().Get("page")
		var payload string
		switch pageParam {
		case "", "1":
			payload = `{"variants":[{"variantNumber":"LGC-029","rarity":"Rare","variantType":"Standard","imageUrl":"https://cdn.example/1.png","set":{"name":"Legacy","prefix":"LGC"},"card":{"name":"Tryndamere, Wrathful","types":["Unit"],"super":"Champion","energy":7,"might":8,"power":1}}],"pagination":{"total":2,"page":1,"limit":1,"totalPages":2,"hasNext":true}}`
		case "2":
			payload = `{"variants":[{"variantNumber":"LGC-223","rarity":"Rare","variantType":"Standard","imageUrl":"https://cdn.example/2.png","set":{"name":"Legacy","prefix":"LGC"},"card":{"name":"Lux, Light of Demacia","types":["Legend"]}}],"pagination":{"total":2,"page":2,"limit":1,"totalPages":2,"hasNext":false}}`
		default:
			http.Error(w, fmt.Sprintf("unexpected page %q", pageParam), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(wrapRSC(payload))
	}))
	t.Cleanup(srv.Close)

	client := scrape.NewPiltoverClient(scrape.PiltoverClientConfig{
		BaseURL:   srv.URL,
		UserAgent: "test",
		MaxPages:  5,
		PageDelay: 0,
	})
	cards, err := client.FetchCards(context.Background())
	if err != nil {
		t.Fatalf("FetchCards: %v", err)
	}
	if len(cards) != 2 {
		t.Fatalf("len(cards) = %d, want 2", len(cards))
	}
	if cards[0].RiftboundID != "lgc-029" || cards[1].RiftboundID != "lgc-223" {
		t.Fatalf("ids = [%s, %s], want [lgc-029, lgc-223]", cards[0].RiftboundID, cards[1].RiftboundID)
	}
}

func TestPiltoverClient_FetchCards_RespectsMaxPagesSafetyCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		payload := `{"variants":[{"variantNumber":"LGC-029","rarity":"Rare","set":{"name":"Legacy","prefix":"LGC"},"card":{"name":"Tryndamere","types":["Unit"]}}],"pagination":{"total":999,"page":1,"limit":1,"totalPages":50,"hasNext":true}}`
		_, _ = w.Write(wrapRSC(payload))
	}))
	t.Cleanup(srv.Close)

	client := scrape.NewPiltoverClient(scrape.PiltoverClientConfig{
		BaseURL:   srv.URL,
		UserAgent: "test",
		MaxPages:  5,
		PageDelay: 0,
	})
	_, err := client.FetchCards(context.Background())
	if err == nil || !strings.Contains(err.Error(), "exceeding safety cap") {
		t.Fatalf("err = %v, want safety cap error", err)
	}
}
