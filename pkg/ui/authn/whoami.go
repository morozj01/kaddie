package authn

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

func (h *Handlers) whoami(w http.ResponseWriter, r *http.Request) {
	v, ok := h.d.Reviewer.Authenticate(w, r)
	if !ok {
		return
	}
	server.WriteJSON(w, v.Identity)
}

const (
	maxClientErrorMessage = 1 << 10
	maxClientErrorStack   = 8 << 10
	maxClientErrorRoute   = 512
)

var jwtLike = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`)

func (h *Handlers) clientErrors(w http.ResponseWriter, r *http.Request) {
	if !h.d.ClientErrorReporting {
		server.WriteError(w, r, http.StatusNotFound, server.CodeNotFound, "client error reporting is off (ui.clientErrorReporting)")
		return
	}
	var in struct {
		Message string `json:"message"`
		Stack   string `json:"stack"`
		Route   string `json:"route"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	route, _, _ := strings.Cut(in.Route, "?")
	route, _, _ = strings.Cut(route, "#")
	h.d.Log.Warn("client error",
		"message", scrub(in.Message, maxClientErrorMessage),
		"stack", scrub(in.Stack, maxClientErrorStack),
		"route", scrub(route, maxClientErrorRoute))
	w.WriteHeader(http.StatusNoContent)
}

func scrub(s string, limit int) string {
	s = jwtLike.ReplaceAllString(s, "[token removed]")
	if len(s) > limit {
		s = s[:limit]
	}
	return s
}
