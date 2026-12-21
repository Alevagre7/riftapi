package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/xalevagre7/riftapi/internal/store"
)

// registerSetRoutes mounts the /sets/* handlers.
func (s *Server) registerSetRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /sets", s.listSets)
	mux.HandleFunc("GET /sets/set-id/{set_id}", s.getSetBySetID)
	mux.HandleFunc("GET /sets/tcgplayer/{id}", s.getSetByTcgPlayerID)
	mux.HandleFunc("GET /sets/cardmarket/{id}", s.getSetByCardmarketID)
	mux.HandleFunc("GET /sets/{id}", s.getSetByID)
}

// listSets handles GET /sets?page=&size=.
func (s *Server) listSets(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	q := r.URL.Query()
	page, err := parseOptionalInt(q.Get("page"), "page")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	size, err := parseOptionalInt(q.Get("size"), "size")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if page < 0 || size < 0 {
		writeError(w, http.StatusBadRequest, "page and size must not be negative")
		return
	}
	rows, total, err := s.store.ListSets(r.Context(), store.ListSetsOptions{Page: page, Size: size})
	if err != nil {
		s.internalError(w, r, "list sets failed", err)
		return
	}

	items := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.Payload)
	}
	writeListEnvelope(w, items, total, page, size)
}

// getSetBySetID handles GET /sets/set-id/{set_id}.
func (s *Server) getSetBySetID(w http.ResponseWriter, r *http.Request) {
	if s.checkSnapshotCache(w, r) {
		return
	}
	setID := r.PathValue("set_id")
	if setID == "" {
		writeError(w, http.StatusBadRequest, "set_id is required")
		return
	}
	row, err := s.store.GetSetByID(r.Context(), setID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "set not found")
			return
		}
		s.internalError(w, r, "set lookup failed", err)
		return
	}
	writeRawJSON(w, http.StatusOK, row.Payload)
}

func (s *Server) getSetByID(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "set UUID lookup not supported (no upstream UUIDs)")
}

func (s *Server) getSetByTcgPlayerID(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "tcgplayer_id is not available in the upstream gallery (ADR-0001)")
}

func (s *Server) getSetByCardmarketID(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "cardmarket_id is not available in the upstream gallery (ADR-0001)")
}
