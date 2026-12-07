// Package server is the HTTP face of kaddie-ui: route registration, the
// security headers of ui §4.4, the JSON error envelope, token-free request
// logging, the kaddie_ui_* metrics, the probes and the embedded SPA.
package server

import (
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"sync/atomic"
)

type Config struct {
	Log     *slog.Logger
	Version string
	// IssuerOrigin is scheme://host of the OIDC issuer, added to form-action.
	IssuerOrigin string
	// Web is the built SPA; it must contain index.html.
	Web fs.FS
	// Ready gates /readyz. Nil means always ready.
	Ready Readiness
}

type Server struct {
	Metrics *Metrics

	mux      *http.ServeMux
	handler  http.Handler
	ready    Readiness
	draining atomic.Bool
}

// New builds the server with the SPA, the API catch-all and the probes
// registered. Register the API routes on Mux before serving Handler.
func New(cfg Config) (*Server, error) {
	if cfg.Log == nil || cfg.Web == nil {
		return nil, errors.New("server: Log and Web are required")
	}
	spa, err := spaHandler(cfg.Web)
	if err != nil {
		return nil, err
	}
	s := &Server{Metrics: NewMetrics(cfg.Version), mux: http.NewServeMux(), ready: cfg.Ready}
	if s.ready == nil {
		s.ready = alwaysReady{}
	}
	// "/" and "/api/" take every method so neither conflicts with the other;
	// the longer pattern wins for /api paths no handler claims.
	s.mux.Handle("/", spa)
	s.mux.HandleFunc("/api/", notFoundAPI)
	s.registerProbes(s.mux)
	s.handler = securityHeaders(contentSecurityPolicy(cfg.IssuerOrigin), observe(cfg.Log, s.Metrics, s.mux))
	return s, nil
}

// Mux is where the route packages register their patterns.
func (s *Server) Mux() *http.ServeMux { return s.mux }

// Handler is the main listener's handler: the mux behind the security
// headers and the request log.
func (s *Server) Handler() http.Handler { return s.handler }

// MetricsHandler serves /metrics, /healthz and /readyz for the metrics
// listener, over plain HTTP.
func (s *Server) MetricsHandler() http.Handler { return s.metricsHandler() }

// Drain makes /readyz fail at once; call it when shutdown starts.
func (s *Server) Drain() { s.draining.Store(true) }
