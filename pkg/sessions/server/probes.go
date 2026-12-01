package server

import (
	"context"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const pingTTL = 5 * time.Second

// Probes serves /livez, /readyz and /metrics (port 9090, plain HTTP).
//
// /livez never looks at a backend. /readyz is ready on a standby once the
// Lease has been observed, and on the leader once the rebuild is done and the
// store answers (Session Store §3.4); it fails at once when shutdown starts.
func (s *Server) Probes(g prometheus.Gatherer) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if reason := s.notReady(r.Context()); reason != "" {
			http.Error(w, reason, http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(g, promhttp.HandlerOpts{}))
	return mux
}

func (s *Server) notReady(ctx context.Context) string {
	if s.Life.shuttingDown.Load() {
		return "shutting down"
	}
	switch s.Life.Phase() {
	case PhaseStandby:
		if !s.Life.leaseObserved.Load() {
			return "lease not observed"
		}
	case PhaseRebuilding:
		return "rebuild in progress"
	case PhaseDraining, PhaseStopped:
		return "not leading"
	case PhaseServing:
		if err := s.storePing(ctx); err != nil {
			return "store unavailable"
		}
	}
	return ""
}

// storePing checks the store at most once per pingTTL.
func (s *Server) storePing(ctx context.Context) error {
	if s.Ping == nil {
		return nil
	}
	s.pingMu.Lock()
	defer s.pingMu.Unlock()
	if !s.pingAt.IsZero() && time.Since(s.pingAt) < pingTTL {
		return s.pingErr
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	s.pingErr, s.pingAt = s.Ping(c), time.Now()
	return s.pingErr
}
