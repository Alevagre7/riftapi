package api

import (
	"net/http"

	"github.com/xalevagre7/riftapi/internal/domain"
	healthcheck "github.com/xalevagre7/riftapi/internal/health"
)

// SyncMinCardCount is the default minimum number of Cards the published
// Snapshot must contain for /health to report status "ok". A successful
// publication below this threshold remains degraded/200.
var SyncMinCardCount = 1100

// root handles GET /. It returns a tiny JSON page describing the API
// and including the Riot "Legal Jibber Jabber" attribution that ADR-0001
// requires on any player-facing surface.
func (s *Server) root(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"name":     "riftapi",
		"version":  "0.1.0",
		"docs":     "https://github.com/xalevagre7/riftapi",
		"upstream": "playriftbound.com",
		"attribution": "This project was created under Riot Games' " +
			"'Legal Jibber Jabber' policy using assets owned by Riot Games. " +
			"Riot Games does not endorse or sponsor this project.",
	})
}

// health handles GET /health. It retains top-level status and degraded fields
// while grouping publication and attempt facts under nullable nested objects.
// A failed latest attempt is error/503 even when the prior Snapshot remains
// available and readable.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	state, err := s.store.State().Get(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":       "error",
			"degraded":     false,
			"snapshot":     nil,
			"last_attempt": nil,
			"error":        err.Error(),
		})
		return
	}

	status := "degraded"
	httpStatus := http.StatusOK
	degraded := true
	switch {
	case state.LastAttempt != nil && state.LastAttempt.Status == domain.SyncStatusFailed:
		status = "error"
		httpStatus = http.StatusServiceUnavailable
		degraded = false
	case healthcheck.IsHealthy(state.Snapshot, state.LastAttempt, s.syncMinCardCount):
		status = "ok"
		degraded = false
	case state.LastAttempt != nil && state.LastAttempt.Status != "" && state.LastAttempt.Status != domain.SyncStatusOK:
		status = "error"
		httpStatus = http.StatusServiceUnavailable
		degraded = false
	}

	writeJSON(w, httpStatus, map[string]any{
		"status":       status,
		"degraded":     degraded,
		"snapshot":     state.Snapshot,
		"last_attempt": state.LastAttempt,
	})
}
