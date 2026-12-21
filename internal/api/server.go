// Package api implements the HTTP surface of riftapi. The handlers
// mirror the card data shape from the upstream gallery (the source of
// truth for the wire format).
package api

import (
	"log/slog"
	"net/http"

	healthcheck "github.com/xalevagre7/riftapi/internal/health"
	"github.com/xalevagre7/riftapi/internal/store"
)

// DefaultSyncMinCardCount is the default minimum number of Cards the
// published Snapshot must contain for /health to report status "ok".
const DefaultSyncMinCardCount = 1100

// Server is the API's HTTP surface. One Server per process; it holds
// the store, health evaluator, logger, and wired routes. There is no
// global mutable state.
type Server struct {
	store  *store.Store
	health healthcheck.Checker
	logger *slog.Logger
}

// NewServer returns a Server backed by s using DefaultSyncMinCardCount.
// The store must already be Open()ed; the Server does not own its lifecycle.
func NewServer(s *store.Store) *Server {
	return NewServerWithMinCardCount(s, DefaultSyncMinCardCount)
}

// NewServerWithMinCardCount wires the health threshold into the server
// instance via internal/health's Checker interface.
func NewServerWithMinCardCount(s *store.Store, minCardCount int) *Server {
	return &Server{
		store:  s,
		health: healthcheck.NewThresholdChecker(minCardCount),
		logger: slog.Default(),
	}
}

// WithLogger configures the structured logger used by middleware and handlers.
// Passing nil keeps the current logger.
func (s *Server) WithLogger(logger *slog.Logger) *Server {
	if logger != nil {
		s.logger = logger
	}
	return s
}

// Routes returns the http.Handler for the API. CORS is applied as the
// outermost layer so every response (including errors) carries CORS headers.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.root)
	mux.HandleFunc("GET /health", s.healthHandler)
	s.registerCardRoutes(mux)
	s.registerSetRoutes(mux)
	s.registerIndexRoutes(mux)
	return corsMiddleware(loggingMiddleware(s.logger, mux))
}
