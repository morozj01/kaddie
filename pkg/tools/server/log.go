package server

import (
	"strconv"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// callRecord is what one call's log line holds (§15.2): never the arguments,
// only their length and hash, and never a result.
type callRecord struct {
	ids       api.IDs
	source    string
	tool      string
	outcome   string
	reason    string
	dur       time.Duration
	bytes     int
	truncated bool
	attr      api.Attribution
	argsLen   int
	argsSHA   string
}

func (s *Server) logCall(r callRecord) {
	attrs := []any{
		"sessionId", r.ids.Session, "runId", r.ids.Run,
		"source", r.source, "tool", r.tool, "outcome", r.outcome, "reason", r.reason,
		"durationMs", r.dur.Milliseconds(), "bytes", r.bytes, "truncated", r.truncated,
		"namespaces", r.attr.Namespaces, "clusterWide", r.attr.ClusterWide,
		"argsLength", r.argsLen, "argsSha256", r.argsSHA,
	}
	if r.reason == api.ReasonForbidden {
		attrs = append(attrs, "audit", true, "event", "read.forbidden")
	}
	s.Log.Info("tool call", attrs...)
}

func itoa(n int) string { return strconv.Itoa(n) }

func quote(s string) string {
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return strconv.Quote(s)
}
