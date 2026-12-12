// Package authn is kaddie-ui's sign-in surface: /api/config, the OIDC code
// exchange and refresh, logout, whoami and the client-error endpoint, plus
// the identity review (SelfSubjectReview) that pkg/ui/proxy shares. It keeps
// no token: the SPA holds them, and the only state here is the discovery
// document, the JWKS and a 60 s cache of reviewed identities.
package authn

import (
	"log/slog"
	"net/http"

	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

// Outcomes of kaddie_ui_auth_total.
const (
	OutcomeSignedIn          = "SignedIn"
	OutcomeSignInFailed      = "SignInFailed"
	OutcomeSignInUnavailable = "SignInUnavailable"
	OutcomeRefreshed         = "Refreshed"
	OutcomeRefreshFailed     = "RefreshFailed"
	OutcomeSignedOut         = "SignedOut"
)

// CodeSignInFailed is the envelope code for a refusal by the identity
// provider or an ID token that does not verify; the message carries the
// provider's error.
const CodeSignInFailed = "SignInFailed"

// Deps is everything the handlers receive from pkg/ui/app.
type Deps struct {
	Log     *slog.Logger
	Metrics *server.Metrics
	// Public is the static part of /api/config; the handler fills in the
	// authorization endpoint and end-session flag from discovery.
	Public   PublicConfig
	Issuer   *Issuer
	Reviewer *Reviewer
	// ClientErrorReporting switches /api/client-errors on (ui §10.4).
	ClientErrorReporting bool
}

type Handlers struct{ d Deps }

func New(d Deps) *Handlers { return &Handlers{d: d} }

// Routes registers this package's routes of Appendix A on mux.
func (h *Handlers) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/config", h.config)
	mux.HandleFunc("POST /api/auth/callback", h.callback)
	mux.HandleFunc("POST /api/auth/refresh", h.refresh)
	mux.HandleFunc("POST /api/auth/logout", h.logout)
	mux.HandleFunc("POST /api/client-errors", h.clientErrors)
	mux.HandleFunc("GET /api/whoami", h.whoami)
}
