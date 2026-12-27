package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xalevagre7/riftapi/internal/store"
)

// listCards handles GET /cards with composable filters, sort, and pagination.
func (s *Server) listCards(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	opts, err := parseListOptions(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, total, err := s.store.ListCards(r.Context(), opts)
	if err != nil {
		s.internalError(w, r, "list cards failed", err)
		return
	}
	writeCardEnvelope(w, rows, total, opts.Page, opts.Size)
}

// searchCards handles GET /cards/search?query=... using SQLite FTS5 with
// relevance ranking and all composable GET /cards filters.
func (s *Server) searchCards(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("query"))
	if query == "" {
		writeError(w, http.StatusBadRequest, "query is required")
		return
	}
	opts, err := parseListOptions(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, total, err := s.store.SearchCards(r.Context(), query, opts)
	if err != nil {
		s.internalError(w, r, "search cards failed", err)
		return
	}
	writeCardEnvelope(w, rows, total, opts.Page, opts.Size)
}

// getCardByTcgPlayerID handles GET /cards/tcgplayer/{id} (always 404).
func (s *Server) getCardByTcgPlayerID(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "tcgplayer_id is not available in the upstream gallery (ADR-0001)")
}

// parseListOptions extracts and validates list/search filter, sort, and
// pagination query parameters.
func parseListOptions(r *http.Request) (store.ListCardsOptions, error) {
	q := r.URL.Query()
	page, err := parseOptionalInt(q.Get("page"), "page")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	size, err := parseOptionalInt(q.Get("size"), "size")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	dir, err := parseOptionalInt(q.Get("dir"), "dir")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	if page < 0 || size < 0 {
		return store.ListCardsOptions{}, fmt.Errorf("page and size must not be negative")
	}
	if dir != -1 && dir != 0 && dir != 1 {
		return store.ListCardsOptions{}, fmt.Errorf("dir must be -1, 0, or 1")
	}
	sort := q.Get("sort")
	switch sort {
	case "", "name", "collector_number", "set_id":
	default:
		return store.ListCardsOptions{}, fmt.Errorf("unsupported sort %q", sort)
	}

	energy, err := parseOptionalIntPtr(q.Get("energy"), "energy")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	might, err := parseOptionalIntPtr(q.Get("might"), "might")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	power, err := parseOptionalIntPtr(q.Get("power"), "power")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	altArt, err := parseOptionalBoolPtr(q.Get("alternate_art"), "alternate_art")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	overnumbered, err := parseOptionalBoolPtr(q.Get("overnumbered"), "overnumbered")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	signature, err := parseOptionalBoolPtr(q.Get("signature"), "signature")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	firstSeenSince, err := parseOptionalTimePtr(q.Get("first_seen_since"), "first_seen_since")
	if err != nil {
		return store.ListCardsOptions{}, err
	}
	updatedSince, err := parseOptionalTimePtr(q.Get("updated_since"), "updated_since")
	if err != nil {
		return store.ListCardsOptions{}, err
	}

	return store.ListCardsOptions{
		SetID:          strings.TrimSpace(q.Get("set_id")),
		Type:           strings.TrimSpace(q.Get("type")),
		Rarity:         strings.TrimSpace(q.Get("rarity")),
		Domain:         strings.TrimSpace(q.Get("domain")),
		Tag:            strings.TrimSpace(q.Get("tag")),
		Energy:         energy,
		Might:          might,
		Power:          power,
		AlternateArt:   altArt,
		Overnumbered:   overnumbered,
		Signature:      signature,
		FirstSeenSince: firstSeenSince,
		UpdatedSince:   updatedSince,
		Sort:           sort,
		Dir:            dir,
		Page:           page,
		Size:           size,
	}, nil
}

func parseOptionalInt(value, name string) (int, error) {
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return n, nil
}

func parseOptionalIntPtr(value, name string) (*int, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return nil, fmt.Errorf("%s must be an integer", name)
	}
	return &n, nil
}

func parseOptionalBoolPtr(value, name string) (*bool, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	b, err := strconv.ParseBool(strings.TrimSpace(value))
	if err != nil {
		return nil, fmt.Errorf("%s must be a boolean", name)
	}
	return &b, nil
}

// parseOptionalTimePtr accepts RFC3339 timestamps (normalized to UTC) or
// YYYY-MM-DD dates (interpreted as YYYY-MM-DDT00:00:00Z).
func parseOptionalTimePtr(value, name string) (*time.Time, error) {
	s := strings.TrimSpace(value)
	if s == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		u := t.UTC()
		return &u, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		u := t.UTC()
		return &u, nil
	}
	return nil, fmt.Errorf("%s must be RFC3339 or YYYY-MM-DD", name)
}
