package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/session/queue"
)

// To add an area of the API, create a file next to agentapi.go with
//
//	func init() { registerRoutes((*Server).fooRoutes) }
//	func (s *Server) fooRoutes() []Route { ... }
//
// Nothing else changes: New mounts every registered group.
var routeGroups []func(*Server) []Route

func registerRoutes(group func(*Server) []Route) { routeGroups = append(routeGroups, group) }

// DefaultMaxBody bounds a request body unless the route says otherwise.
const DefaultMaxBody = 64 << 10

// Route is one operation. The pipeline runs, in this order and stopping at
// the first failure (Session Store §8): the lifecycle gate, authentication
// and the caller class, Authorize, the kill switch, then Handle.
type Route struct {
	Method, Path string
	// Op names the operation in logs.
	Op string
	// Class is the caller class the route accepts.
	Class authn.RouteClass
	// Write marks a route that changes state. While the process drains,
	// writes answer NotLeader and reads continue.
	Write bool
	// Guarded routes are refused with Halted when the kill switch is on.
	Guarded bool
	// MaxBody is the largest request body; zero means DefaultMaxBody.
	MaxBody int64
	// Authorize runs after the caller is known. Nil asks nothing beyond the
	// caller class (the agent routes, which the lease fences instead).
	Authorize func(ctx context.Context, p authn.Principal, r *http.Request) error
	// Handle does the work and writes the success response. A returned error
	// becomes the §7.2 envelope through errorTable.
	Handle func(w http.ResponseWriter, r *http.Request, p authn.Principal) error
}

// statusWriter records the status for the request log and passes Flush
// through, which streaming routes need.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) pipeline(rt Route) http.Handler {
	maxBody := rt.MaxBody
	if maxBody == 0 {
		maxBody = DefaultMaxBody
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		start := time.Now()
		w := &statusWriter{ResponseWriter: rw}
		code := ""
		if err := s.run(w, r, rt, maxBody); err != nil {
			code = s.fail(w, err).code
		}
		s.logRequest(r, rt, w.status, code, start)
	})
}

func (s *Server) run(w http.ResponseWriter, r *http.Request, rt Route, maxBody int64) error {
	if err := s.gate(rt); err != nil {
		return err
	}
	if r.ContentLength > maxBody {
		return errTooLargeBody
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)

	p, err := s.Authn.Authenticate(r.Context(), r, rt.Class)
	if err != nil {
		return err
	}
	if rt.Authorize != nil {
		if err := rt.Authorize(r.Context(), p, r); err != nil {
			return err
		}
	}
	if rt.Guarded {
		if err := s.checkMode(r.Context()); err != nil {
			return err
		}
	}
	return rt.Handle(w, r, p)
}

func (s *Server) gate(rt Route) error {
	switch s.Life.Phase() {
	case PhaseStandby, PhaseStopped:
		return ErrNotLeader
	case PhaseRebuilding:
		return ErrNotReady
	case PhaseDraining:
		if rt.Write {
			return ErrNotLeader
		}
	}
	return nil
}

func (s *Server) checkMode(ctx context.Context) error {
	if s.Mode == nil {
		return nil
	}
	halted, err := s.Mode.Halted(ctx)
	if halted || err != nil {
		return queue.ErrHalted
	}
	return nil
}

func (s *Server) fail(w http.ResponseWriter, err error) rule {
	r := writeError(w, err)
	s.Metrics.rejected(r.code)
	if r.code == CodeInternal {
		s.Log.Error("unclassified error", "error", err.Error())
	}
	return r
}

func (s *Server) logRequest(r *http.Request, rt Route, status int, code string, start time.Time) {
	level := slogLevel(status)
	s.Log.Log(r.Context(), level, "request", "op", rt.Op, "status", status, "code", code,
		"durationMs", time.Since(start).Milliseconds(), "runId", r.PathValue("run"), "sessionId", r.PathValue("id"))
}

// decode reads the JSON body into v: unknown fields and trailing data are
// refused, and a body past the route's limit is TooLarge.
func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return bodyError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return invalid("trailing data after the JSON body")
		}
		return bodyError(err)
	}
	return nil
}

func bodyError(err error) error {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return errTooLargeBody
	}
	return invalid("malformed JSON body")
}
