package api

import (
	"net/http"

	healthcheck "github.com/xalevagre7/riftapi/internal/health"
)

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

// healthHandler handles GET /health. It delegates the tri-state verdict
// (ok/degraded/error, HTTP 200/503, degraded bool) to internal/health.Checker
// and never leaks raw database errors on 503.
func (s *Server) healthHandler(w http.ResponseWriter, r *http.Request) {
	state, err := s.store.GetHealthState(r.Context())
	if err != nil {
		s.logger.Error("health state lookup failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status":       healthcheck.StatusError,
			"degraded":     false,
			"snapshot":     nil,
			"last_attempt": nil,
			"error":        "database unavailable",
		})
		return
	}

	verdict := s.health.Evaluate(state)
	writeJSON(w, verdict.HTTPStatus, map[string]any{
		"status":       verdict.Status,
		"degraded":     verdict.Degraded,
		"snapshot":     state.Snapshot,
		"last_attempt": state.LastAttempt,
	})
}
