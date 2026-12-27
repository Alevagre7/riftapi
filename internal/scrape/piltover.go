package scrape

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/xalevagre7/riftapi/internal/domain"
)

const (
	// PiltoverSourceName is stored in Metadata.Source for cards supplied by the
	// Piltover Archive supplemental overlay.
	PiltoverSourceName = "piltoverarchive"

	defaultPiltoverBaseURL   = "https://piltoverarchive.com"
	defaultPiltoverMaxPages  = 25
	defaultPiltoverPageDelay = 250 * time.Millisecond
)

// PiltoverClientConfig configures the Piltover Archive overlay scraper.
type PiltoverClientConfig struct {
	BaseURL    string
	UserAgent  string
	Timeout    time.Duration
	MaxRetries int
	MaxPages   int
	PageDelay  time.Duration
}

// PiltoverClient fetches paginated card listings from Piltover Archive and
// transforms them into domain.Card values. It satisfies OverlaySource.
type PiltoverClient struct {
	http      *Client
	maxPages  int
	pageDelay time.Duration
}

// NewPiltoverClient constructs a PiltoverClient using the shared retry/timeout
// HTTP client logic.
func NewPiltoverClient(cfg PiltoverClientConfig) *PiltoverClient {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = defaultPiltoverBaseURL
	}
	if cfg.MaxPages <= 0 {
		cfg.MaxPages = defaultPiltoverMaxPages
	}
	if cfg.PageDelay < 0 {
		cfg.PageDelay = defaultPiltoverPageDelay
	}
	return &PiltoverClient{
		http: NewClient(ClientConfig{
			BaseURL:    cfg.BaseURL,
			UserAgent:  cfg.UserAgent,
			Timeout:    cfg.Timeout,
			MaxRetries: cfg.MaxRetries,
		}),
		maxPages:  cfg.MaxPages,
		pageDelay: cfg.PageDelay,
	}
}

// PageURL returns the paginated /cards URL for a 1-indexed page number.
func (c *PiltoverClient) PageURL(page int) string {
	if page <= 1 {
		return c.http.cfg.BaseURL + "/cards"
	}
	return fmt.Sprintf("%s/cards?page=%d", c.http.cfg.BaseURL, page)
}

// FetchCards scrapes all pages of /cards from Piltover Archive and transforms
// each valid variant into a domain.Card tagged with Metadata.Source = "piltoverarchive".
func (c *PiltoverClient) FetchCards(ctx context.Context) ([]*domain.Card, error) {
	firstBody, err := c.http.fetchURL(ctx, c.PageURL(1))
	if err != nil {
		return nil, fmt.Errorf("fetch piltover page 1: %w", err)
	}
	firstPage, err := ParsePiltoverPage(firstBody)
	if err != nil {
		return nil, fmt.Errorf("parse piltover page 1: %w", err)
	}

	totalPages := firstPage.Pagination.TotalPages
	if totalPages <= 0 {
		totalPages = 1
	}
	if totalPages > c.maxPages {
		return nil, fmt.Errorf("piltover reported %d pages, exceeding safety cap %d", totalPages, c.maxPages)
	}

	capacity := firstPage.Pagination.Total
	if capacity < len(firstPage.Variants) {
		capacity = len(firstPage.Variants)
	}
	cards := make([]*domain.Card, 0, capacity)
	appendVariants := func(variants []PiltoverVariant) {
		for _, v := range variants {
			card, err := TransformPiltoverVariant(v)
			if err != nil {
				continue
			}
			cards = append(cards, card)
		}
	}
	appendVariants(firstPage.Variants)

	for pageNum := 2; pageNum <= totalPages; pageNum++ {
		if c.pageDelay > 0 {
			if err := sleepWithContext(ctx, c.pageDelay); err != nil {
				return nil, fmt.Errorf("piltover page delay before page %d: %w", pageNum, err)
			}
		}
		body, err := c.http.fetchURL(ctx, c.PageURL(pageNum))
		if err != nil {
			return nil, fmt.Errorf("fetch piltover page %d: %w", pageNum, err)
		}
		parsed, err := ParsePiltoverPage(body)
		if err != nil {
			return nil, fmt.Errorf("parse piltover page %d: %w", pageNum, err)
		}
		appendVariants(parsed.Variants)
	}

	if len(cards) == 0 {
		return nil, fmt.Errorf("piltover returned 0 valid cards across %d pages", totalPages)
	}
	return cards, nil
}

// --- Piltover Archive RSC payload types -----------------------------------

// PiltoverPage is the parsed cards payload extracted from a single Piltover
// Archive /cards HTML response.
type PiltoverPage struct {
	Variants   []PiltoverVariant  `json:"variants"`
	Pagination PiltoverPagination `json:"pagination"`
}

// PiltoverPagination is the pagination block embedded alongside variants.
type PiltoverPagination struct {
	Total      int  `json:"total"`
	Page       int  `json:"page"`
	Limit      int  `json:"limit"`
	TotalPages int  `json:"totalPages"`
	HasNext    bool `json:"hasNext"`
}

// PiltoverVariant models one card print in Piltover Archive's SSR payload.
type PiltoverVariant struct {
	ID            string          `json:"id"`
	VariantNumber string          `json:"variantNumber"`
	Rarity        string          `json:"rarity"`
	VariantType   string          `json:"variantType"`
	VariantTypes  []string        `json:"variantTypes"`
	ImageURL      string          `json:"imageUrl"`
	FlavorText    string          `json:"flavorText"`
	Artist        string          `json:"artist"`
	ReleaseDate   string          `json:"releaseDate"`
	Set           PiltoverSet     `json:"set"`
	Card          PiltoverCardRef `json:"card"`
}

// PiltoverSet is the set metadata attached to a variant.
type PiltoverSet struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Prefix      string `json:"prefix"`
	ReleaseDate string `json:"releaseDate"`
}

// PiltoverCardRef is the rules-level card object nested inside a variant.
type PiltoverCardRef struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Types       []string        `json:"types"`
	Type        string          `json:"type"`
	Super       string          `json:"super"`
	Description string          `json:"description"`
	Effect      string          `json:"effect"`
	Energy      *int            `json:"energy"`
	Might       *int            `json:"might"`
	Power       *int            `json:"power"`
	Tags        []string        `json:"tags"`
	Colors      []PiltoverColor `json:"colors"`
}

// PiltoverColor is a domain entry on a Piltover Archive card.
type PiltoverColor struct {
	Name string `json:"name"`
}

// --- RSC extraction & parsing ---------------------------------------------

var (
	nextFPushPrefix  = []byte(`self.__next_f.push([1,"`)
	variantsJSONMark = `{"variants":[`
)

// ParsePiltoverPage extracts and decodes the Next.js App Router RSC payload
// from a Piltover Archive /cards HTML page.
func ParsePiltoverPage(html []byte) (*PiltoverPage, error) {
	decoded := extractNextFPayload(html)
	if decoded == "" {
		return nil, fmt.Errorf("Next.js RSC self.__next_f payload not found")
	}

	idx := strings.Index(decoded, variantsJSONMark)
	if idx < 0 {
		return nil, fmt.Errorf("variants JSON payload not found in RSC stream")
	}

	var page PiltoverPage
	dec := json.NewDecoder(strings.NewReader(decoded[idx:]))
	if err := dec.Decode(&page); err != nil {
		return nil, fmt.Errorf("decoding Piltover variants payload: %w", err)
	}
	if len(page.Variants) == 0 {
		return nil, fmt.Errorf("Piltover variants payload is empty")
	}
	return &page, nil
}

// extractNextFPayload concatenates every `self.__next_f.push([1,"..."])`
// string chunk in html using a linear byte scan so escaped quotes and large
// payloads never suffer regex backtracking.
func extractNextFPayload(html []byte) string {
	var out strings.Builder
	pos := 0
	for pos < len(html) {
		rel := bytes.Index(html[pos:], nextFPushPrefix)
		if rel < 0 {
			break
		}
		quoteStart := pos + rel + len(nextFPushPrefix) - 1 // points at opening '"'
		i := quoteStart + 1
		escaped := false
		quoteEnd := -1
		for i < len(html) {
			b := html[i]
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				quoteEnd = i
				break
			}
			i++
		}
		if quoteEnd < 0 {
			break
		}
		var chunk string
		if err := json.Unmarshal(html[quoteStart:quoteEnd+1], &chunk); err == nil {
			out.WriteString(chunk)
		}
		pos = quoteEnd + 1
	}
	return out.String()
}

// --- transformation -------------------------------------------------------

// TransformPiltoverVariant converts one Piltover Archive variant into
// riftapi's canonical domain.Card wire shape with Metadata.Source set to
// "piltoverarchive".
func TransformPiltoverVariant(v PiltoverVariant) (*domain.Card, error) {
	variantNum := strings.TrimSpace(v.VariantNumber)
	if variantNum == "" {
		return nil, fmt.Errorf("piltover variant has empty variantNumber")
	}
	name := strings.TrimSpace(v.Card.Name)
	if name == "" {
		return nil, fmt.Errorf("piltover variant %s has empty card name", variantNum)
	}
	setID := strings.ToUpper(strings.TrimSpace(v.Set.Prefix))
	if setID == "" {
		return nil, fmt.Errorf("piltover variant %s has empty set prefix", variantNum)
	}

	riftboundID := normalizePiltoverID(variantNum)
	cardType := piltoverCardType(v.Card)
	supertype := strings.TrimSpace(v.Card.Super)
	plainText := piltoverPlainText(v.Card.Description, v.Card.Effect)

	domains := make([]string, 0, len(v.Card.Colors))
	for _, c := range v.Card.Colors {
		if label := strings.TrimSpace(c.Name); label != "" {
			domains = append(domains, label)
		}
	}

	var tags *[]string
	if len(v.Card.Tags) > 0 {
		copied := make([]string, 0, len(v.Card.Tags))
		for _, t := range v.Card.Tags {
			if s := strings.TrimSpace(t); s != "" {
				copied = append(copied, s)
			}
		}
		if len(copied) > 0 {
			tags = &copied
		}
	}

	artist := strings.TrimSpace(v.Artist)
	if artist == "-" {
		artist = ""
	}

	orientation := "portrait"
	if strings.EqualFold(cardType, "Battlefield") {
		orientation = "landscape"
	}

	card := &domain.Card{
		ID:              riftboundID,
		Name:            name,
		RiftboundID:     riftboundID,
		CollectorNumber: parsePiltoverCollectorNumber(variantNum),
		PublicCode:      variantNum,
		Attributes:      buildPiltoverAttributes(cardType, supertype, v.Card.Energy, v.Card.Might, v.Card.Power),
		Classification: domain.Classification{
			Type:      cardType,
			Supertype: nilPtrIfEmpty(supertype),
			Rarity:    strings.TrimSpace(v.Rarity),
			Domain:    domains,
		},
		Text: domain.Text{
			Rich:    plainText,
			Plain:   plainText,
			Flavour: nilPtrIfEmpty(strings.TrimSpace(v.FlavorText)),
		},
		Set: domain.CardSet{
			SetID: setID,
			Label: strings.TrimSpace(v.Set.Name),
		},
		Media: domain.Media{
			ImageURL:          strings.TrimSpace(v.ImageURL),
			Artist:            nilPtrIfEmpty(artist),
			AccessibilityText: nil,
		},
		Tags:        tags,
		Orientation: orientation,
		Metadata: domain.Metadata{
			CleanName:    cleanName(name),
			UpdatedOn:    nil,
			AlternateArt: hasPiltoverVariantType(v, "Alt Art") || isAlternateArt(riftboundID),
			Overnumbered: hasPiltoverVariantType(v, "Overnumbered"),
			Signature:    strings.EqualFold(supertype, "Signature"),
			Source:       PiltoverSourceName,
		},
	}
	return card, nil
}

// normalizePiltoverID aligns Piltover Archive's variantNumber with
// playriftbound.com's riftbound_id convention. Signed overnumbered cards end
// with "*" on Piltover Archive (e.g. "OGN-299*") and "-star" on
// playriftbound.com ("ogn-299-star").
func normalizePiltoverID(variantNumber string) string {
	id := strings.ToLower(strings.TrimSpace(variantNumber))
	if strings.HasSuffix(id, "*") {
		id = strings.TrimSuffix(id, "*") + "-star"
	}
	return id
}

// parsePiltoverCollectorNumber extracts the first contiguous run of digits
// after the first '-' in variantNumber (e.g. "LGC-223" -> 223, "LGC-T06" -> 6,
// "RAD-R01b" -> 1, "RAD-168*" -> 168, "OGN-193b-Regionals" -> 193).
func parsePiltoverCollectorNumber(variantNumber string) int {
	idx := strings.IndexByte(variantNumber, '-')
	if idx < 0 || idx+1 >= len(variantNumber) {
		return 0
	}
	rest := variantNumber[idx+1:]
	start := -1
	for i := 0; i < len(rest); i++ {
		if rest[i] >= '0' && rest[i] <= '9' {
			start = i
			break
		}
	}
	if start < 0 {
		return 0
	}
	end := start
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	n, err := strconv.Atoi(rest[start:end])
	if err != nil {
		return 0
	}
	return n
}

func piltoverCardType(c PiltoverCardRef) string {
	for _, t := range c.Types {
		if s := strings.TrimSpace(t); s != "" {
			return s
		}
	}
	return strings.TrimSpace(c.Type)
}

func piltoverPlainText(description, effect string) string {
	desc := strings.TrimSpace(description)
	eff := strings.TrimSpace(effect)
	switch {
	case desc == "" && eff == "":
		return ""
	case eff == "":
		return desc
	case desc == "":
		return eff
	case strings.Contains(desc, eff):
		return desc
	default:
		return desc + "\n" + eff
	}
}

func buildPiltoverAttributes(cardType, supertype string, energy, might, power *int) *domain.Attributes {
	switch strings.ToLower(cardType) {
	case "battlefield", "legend", "rune":
		return nil
	}

	eVal := derefInt(energy)
	mVal := derefInt(might)
	pVal := derefInt(power)

	// Token cards without real stats (e.g. Scrap Gear token or XP Tracker) carry
	// all-zero placeholder stats on Piltover Archive.
	if strings.EqualFold(supertype, "Token") && eVal == 0 && mVal == 0 && pVal == 0 {
		return nil
	}

	var a domain.Attributes
	set := false

	switch strings.ToLower(cardType) {
	case "unit":
		if energy != nil {
			v := eVal
			a.Energy = &v
			set = true
		}
		if might != nil {
			v := mVal
			a.Might = &v
			set = true
		}
		if pVal > 0 {
			v := pVal
			a.Power = &v
			set = true
		}
	case "spell", "gear":
		if energy != nil {
			v := eVal
			a.Energy = &v
			set = true
		}
		if mVal > 0 {
			v := mVal
			a.Might = &v
			set = true
		}
		if pVal > 0 {
			v := pVal
			a.Power = &v
			set = true
		}
	default:
		if eVal > 0 {
			v := eVal
			a.Energy = &v
			set = true
		}
		if mVal > 0 {
			v := mVal
			a.Might = &v
			set = true
		}
		if pVal > 0 {
			v := pVal
			a.Power = &v
			set = true
		}
	}

	if !set {
		return nil
	}
	return &a
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func hasPiltoverVariantType(v PiltoverVariant, want string) bool {
	if strings.Contains(strings.ToLower(v.VariantType), strings.ToLower(want)) {
		return true
	}
	for _, vt := range v.VariantTypes {
		if strings.EqualFold(strings.TrimSpace(vt), want) {
			return true
		}
	}
	return false
}
