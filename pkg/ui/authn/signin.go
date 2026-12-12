package authn

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const maxBody = 16 << 10

type tokensResponse struct {
	IDToken      string `json:"idToken"`
	RefreshToken string `json:"refreshToken,omitempty"`
	ExpiresAt    int64  `json:"expiresAt"`
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v); err != nil {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "the request body is not the JSON this route takes")
		return false
	}
	return true
}

func (h *Handlers) callback(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code         string `json:"code"`
		CodeVerifier string `json:"codeVerifier"`
		RedirectURI  string `json:"redirectURI"`
		Nonce        string `json:"nonce"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Code == "" || in.CodeVerifier == "" || in.RedirectURI == "" || in.Nonce == "" {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "code, codeVerifier, redirectURI and nonce are required")
		return
	}
	server.Annotate(r).Upstream = "issuer"
	tok, err := h.d.Issuer.Exchange(r.Context(), in.Code, in.CodeVerifier, in.RedirectURI, in.Nonce)
	if err != nil {
		h.signInError(w, r, err, false)
		return
	}
	h.d.Metrics.Auth.WithLabelValues(OutcomeSignedIn).Inc()
	writeTokens(w, tok)
}

func (h *Handlers) refresh(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RefreshToken string `json:"refreshToken"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.RefreshToken == "" {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "refreshToken is required")
		return
	}
	server.Annotate(r).Upstream = "issuer"
	tok, err := h.d.Issuer.Refresh(r.Context(), in.RefreshToken)
	if err != nil {
		h.signInError(w, r, err, true)
		return
	}
	h.d.Metrics.Auth.WithLabelValues(OutcomeRefreshed).Inc()
	writeTokens(w, tok)
}

func writeTokens(w http.ResponseWriter, t Tokens) {
	server.WriteJSON(w, tokensResponse{IDToken: t.IDToken, RefreshToken: t.RefreshToken, ExpiresAt: t.Expiry.Unix()})
}

func (h *Handlers) signInError(w http.ResponseWriter, r *http.Request, err error, refresh bool) {
	failed, status, code := OutcomeSignInFailed, http.StatusBadRequest, CodeSignInFailed
	if refresh {
		failed, status, code = OutcomeRefreshFailed, http.StatusUnauthorized, server.CodeUnauthenticated
	}
	var pe *ProviderError
	var ie *ErrIDToken
	switch {
	case errors.As(err, &pe):
		h.d.Metrics.Auth.WithLabelValues(failed).Inc()
		msg := "the identity provider refused it: " + clean(pe.Code)
		if pe.Description != "" {
			msg += ": " + clean(pe.Description)
		}
		server.WriteError(w, r, status, code, msg)
	case errors.As(err, &ie):
		h.d.Metrics.Auth.WithLabelValues(failed).Inc()
		server.WriteError(w, r, status, code, ie.Error())
	default:
		h.d.Metrics.Auth.WithLabelValues(OutcomeSignInUnavailable).Inc()
		h.d.Log.Warn("sign-in unavailable", "reason", server.CodeSignInUnavailable, "cause", err.Error())
		server.WriteError(w, r, http.StatusServiceUnavailable, server.CodeSignInUnavailable,
			"sign-in is unavailable because the identity provider cannot be reached; viewers already signed in are not affected")
	}
}

func clean(s string) string {
	const limit = 300
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	if len(s) > limit {
		s = s[:limit]
	}
	return s
}

func (h *Handlers) logout(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PostLogoutRedirectURI string `json:"postLogoutRedirectURI"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.PostLogoutRedirectURI != "" {
		if u, err := url.Parse(in.PostLogoutRedirectURI); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "postLogoutRedirectURI must be an absolute http(s) URL")
			return
		}
	}
	h.d.Metrics.Auth.WithLabelValues(OutcomeSignedOut).Inc()
	out := struct {
		EndSessionURL string `json:"endSessionURL,omitempty"`
	}{EndSessionURL: h.d.Issuer.EndSessionURL(in.PostLogoutRedirectURI)}
	server.WriteJSON(w, out)
}
