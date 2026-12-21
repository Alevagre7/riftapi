package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/xalevagre7/riftapi/internal/store"
)

// registerCardRoutes mounts the /cards/* handlers.
func (s *Server) registerCardRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /cards", s.listCards)
	mux.HandleFunc("GET /cards/search", s.searchCards)
	mux.HandleFunc("GET /cards/random", s.getRandomCard)
	mux.HandleFunc("GET /cards/variants/{riftbound_id}", s.getCardVariants)
	mux.HandleFunc("GET /cards/tcgplayer/{id}", s.getCardByTcgPlayerID)
	mux.HandleFunc("GET /cards/name", s.listCardsByName)
	mux.HandleFunc("GET /cards/riftbound/{id}", s.getCardsByRiftboundID)
	mux.HandleFunc("GET /cards/{id}", s.getCardByID)
}

// listCardsByName handles GET /cards/name?fuzzy=X or ?exact=X.
func (s *Server) listCardsByName(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	ctx := r.Context()

	var (
		rows []*store.CardRow
		err  error
	)
	if exact := strings.TrimSpace(r.URL.Query().Get("exact")); exact != "" {
		rows, err = s.store.SearchCardsByExactName(ctx, exact)
	} else if fuzzy := strings.TrimSpace(r.URL.Query().Get("fuzzy")); fuzzy != "" {
		rows, err = s.store.SearchCardsByName(ctx, fuzzy, 0)
	} else {
		writeError(w, http.StatusBadRequest, "either fuzzy or exact query parameter is required")
		return
	}
	if err != nil {
		s.internalError(w, r, "cards name lookup failed", err)
		return
	}
	writeCardEnvelope(w, rows, len(rows), 1, store.DefaultPageSize)
}

// getCardByID handles GET /cards/{id}.
func (s *Server) getCardByID(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}

	row, err := s.store.GetCardByRiftboundID(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "card not found")
			return
		}
		s.internalError(w, r, "card lookup failed", err)
		return
	}

	writeRawJSON(w, http.StatusOK, row.Payload)
}

// getCardVariants handles GET /cards/variants/{riftbound_id}.
// Groups all cards sharing the target card's set_id and collector_number.
func (s *Server) getCardVariants(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	id := r.PathValue("riftbound_id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "riftbound_id is required")
		return
	}

	base, variants, err := s.store.ListCardVariants(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "card not found")
			return
		}
		s.internalError(w, r, "card variants lookup failed", err)
		return
	}

	items := make([]json.RawMessage, 0, len(variants))
	for _, row := range variants {
		items = append(items, row.Payload)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"riftbound_id":     base.RiftboundID,
		"set_id":           base.SetID,
		"collector_number": base.CollectorNumber,
		"total":            len(items),
		"items":            items,
	})
}

// getRandomCard handles GET /cards/random. Never caches with ETag/304.
func (s *Server) getRandomCard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	row, err := s.store.GetRandomCard(r.Context())
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "no cards in store")
			return
		}
		s.internalError(w, r, "random card lookup failed", err)
		return
	}
	writeRawJSON(w, http.StatusOK, row.Payload)
}

// getCardsByRiftboundID handles GET /cards/riftbound/{id}. Returns an array
// (empty array [] on miss) encoded safely via json.RawMessage.
func (s *Server) getCardsByRiftboundID(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}

	row, err := s.store.GetCardByRiftboundID(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusOK, []json.RawMessage{})
			return
		}
		s.internalError(w, r, "cards riftbound lookup failed", err)
		return
	}

	writeJSON(w, http.StatusOK, []json.RawMessage{row.Payload})
}
