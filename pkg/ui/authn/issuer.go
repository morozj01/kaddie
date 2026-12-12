package authn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

const issuerTimeout = 10 * time.Second

// IssuerConfig is what kaddie-ui knows about its identity provider.
type IssuerConfig struct {
	URL      string
	ClientID string
	// SecretFile holds the client secret of a confidential client; empty for
	// a public client. It is read on every exchange, so a rotated Secret
	// takes effect.
	SecretFile string
	// CAFile is an extra CA bundle for an issuer with a private CA.
	CAFile  string
	Metrics *server.Metrics
	Now     func() time.Time
}

// Issuer is the OIDC provider as discovery described it. Discovery and the
// JWKS load once; after that the loaded state stays, so an issuer outage later only fails the calls
// that need the issuer, which are the code exchange and refresh.
type Issuer struct {
	cfg    IssuerConfig
	client *http.Client
	now    func() time.Time

	loadMu sync.Mutex
	mu     sync.RWMutex
	st     *issuerState
}

type issuerState struct {
	endpoint   oauth2.Endpoint
	endSession string
	verifier   *oidc.IDTokenVerifier
}

func NewIssuer(cfg IssuerConfig) *Issuer {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	rt := http.RoundTripper(upstream.NewTransport(cfg.CAFile, upstream.Options{SystemRoots: true}))
	if cfg.Metrics != nil {
		rt = upstream.Timed(rt, cfg.Metrics.UpstreamLatency.WithLabelValues("issuer"))
	}
	return &Issuer{cfg: cfg, now: now, client: &http.Client{Transport: rt, Timeout: issuerTimeout}}
}

// Load fetches the discovery document and the JWKS. It is safe to call
// repeatedly; once it has succeeded it does nothing.
func (i *Issuer) Load(ctx context.Context) error {
	_, err := i.state(ctx)
	return err
}

func (i *Issuer) loaded() *issuerState {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.st
}

func (i *Issuer) state(ctx context.Context) (*issuerState, error) {
	if st := i.loaded(); st != nil {
		return st, nil
	}
	i.loadMu.Lock()
	defer i.loadMu.Unlock()
	if st := i.loaded(); st != nil {
		return st, nil
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, i.client), issuerTimeout)
	defer cancel()
	provider, err := oidc.NewProvider(ctx, i.cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("discovery at %s/.well-known/openid-configuration: %w", strings.TrimRight(i.cfg.URL, "/"), err)
	}
	var doc struct {
		JWKSURI    string   `json:"jwks_uri"`
		EndSession string   `json:"end_session_endpoint"`
		Algs       []string `json:"id_token_signing_alg_values_supported"`
	}
	if err := provider.Claims(&doc); err != nil {
		return nil, fmt.Errorf("discovery document: %w", err)
	}
	if doc.JWKSURI == "" {
		return nil, errors.New("discovery document has no jwks_uri")
	}
	if provider.Endpoint().AuthURL == "" || provider.Endpoint().TokenURL == "" {
		return nil, errors.New("discovery document lacks authorization_endpoint or token_endpoint")
	}
	keys := newKeySet(doc.JWKSURI, i.client, i.now)
	if err := keys.Load(ctx); err != nil {
		return nil, fmt.Errorf("JWKS at %s: %w", doc.JWKSURI, err)
	}
	st := &issuerState{
		endpoint:   provider.Endpoint(),
		endSession: doc.EndSession,
		verifier: oidc.NewVerifier(i.cfg.URL, keys, &oidc.Config{
			ClientID:             i.cfg.ClientID,
			SupportedSigningAlgs: algNames(doc.Algs),
			Now:                  i.now,
		}),
	}
	i.mu.Lock()
	i.st = st
	i.mu.Unlock()
	return st, nil
}

// algNames keeps the discovered algorithms kaddie-ui accepts; none listed
// means RS256, which OIDC makes the default.
func algNames(discovered []string) []string {
	var out []string
	for _, a := range discovered {
		for _, ok := range asymmetricSigningAlgs {
			if string(ok) == a {
				out = append(out, a)
			}
		}
	}
	if len(out) == 0 {
		return []string{oidc.RS256}
	}
	return out
}

// Endpoints reports what the SPA needs from discovery: the authorization
// endpoint and whether RP-initiated logout exists. Both are empty/false until
// discovery has loaded.
func (i *Issuer) Endpoints() (authorization string, endSession bool) {
	st := i.loaded()
	if st == nil {
		return "", false
	}
	return st.endpoint.AuthURL, st.endSession != ""
}

// EndSessionURL builds the RP-initiated logout URL, or "" when the issuer
// advertises no end_session_endpoint. The URL never carries id_token_hint;
// client_id identifies the client instead (OpenID RP-Initiated Logout 1.0 §2).
func (i *Issuer) EndSessionURL(postLogoutRedirectURI string) string {
	st := i.loaded()
	if st == nil || st.endSession == "" {
		return ""
	}
	u, err := url.Parse(st.endSession)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("client_id", i.cfg.ClientID)
	if postLogoutRedirectURI != "" {
		q.Set("post_logout_redirect_uri", postLogoutRedirectURI)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Tokens is a verified sign-in or refresh result.
type Tokens struct {
	IDToken      string
	RefreshToken string
	Expiry       time.Time
}

// ProviderError is the identity provider's own refusal, shown to the viewer.
type ProviderError struct {
	// Code and Description are the provider's error and error_description.
	Code, Description string
	Status            int
}

func (e *ProviderError) Error() string {
	if e.Description == "" {
		return e.Code
	}
	return e.Code + ": " + e.Description
}

// ErrIssuerUnavailable means the issuer could not be reached, or answered 5xx.
var ErrIssuerUnavailable = errors.New("the identity provider is unavailable")

// ErrIDToken means the provider answered but its ID token did not verify (or
// was missing). The text names the failed check, never the token.
type ErrIDToken struct{ Reason string }

func (e *ErrIDToken) Error() string { return "the ID token was refused: " + e.Reason }

func (i *Issuer) oauth(st *issuerState, redirectURI string) (*oauth2.Config, error) {
	secret, err := i.secret()
	if err != nil {
		return nil, err
	}
	style := oauth2.AuthStyleInParams
	if secret != "" {
		style = oauth2.AuthStyleAutoDetect
	}
	return &oauth2.Config{
		ClientID: i.cfg.ClientID, ClientSecret: secret, RedirectURL: redirectURI,
		Endpoint: oauth2.Endpoint{AuthURL: st.endpoint.AuthURL, TokenURL: st.endpoint.TokenURL, AuthStyle: style},
	}, nil
}

func (i *Issuer) secret() (string, error) {
	if i.cfg.SecretFile == "" {
		return "", nil
	}
	b, err := os.ReadFile(i.cfg.SecretFile)
	if err != nil {
		return "", fmt.Errorf("client secret file %s is unreadable", i.cfg.SecretFile)
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

// Exchange trades an authorization code (with its PKCE verifier) for tokens
// and verifies the ID token: signature against the JWKS, iss, aud, exp and the
// nonce the SPA sent. Nothing is kept.
func (i *Issuer) Exchange(ctx context.Context, code, verifier, redirectURI, nonce string) (Tokens, error) {
	st, err := i.state(ctx)
	if err != nil {
		return Tokens{}, fmt.Errorf("%w: %w", ErrIssuerUnavailable, err)
	}
	conf, err := i.oauth(st, redirectURI)
	if err != nil {
		return Tokens{}, err
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, i.client), issuerTimeout)
	defer cancel()
	tok, err := conf.Exchange(ctx, code, oauth2.SetAuthURLParam("code_verifier", verifier))
	if err != nil {
		return Tokens{}, classifyTokenError(err)
	}
	return i.verified(ctx, st, tok, nonce, true)
}

// Refresh exchanges a refresh token. The provider may rotate it; the result
// carries whichever refresh token is current.
func (i *Issuer) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	st, err := i.state(ctx)
	if err != nil {
		return Tokens{}, fmt.Errorf("%w: %w", ErrIssuerUnavailable, err)
	}
	conf, err := i.oauth(st, "")
	if err != nil {
		return Tokens{}, err
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, i.client), issuerTimeout)
	defer cancel()
	tok, err := conf.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		return Tokens{}, classifyTokenError(err)
	}
	return i.verified(ctx, st, tok, "", false)
}

func (i *Issuer) verified(ctx context.Context, st *issuerState, tok *oauth2.Token, nonce string, checkNonce bool) (Tokens, error) {
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return Tokens{}, &ErrIDToken{Reason: "the provider returned no id_token (is the openid scope granted?)"}
	}
	idt, err := st.verifier.Verify(ctx, raw)
	if err != nil {
		if errors.Is(err, errKeysUnavailable) {
			return Tokens{}, fmt.Errorf("%w: %w", ErrIssuerUnavailable, err)
		}
		return Tokens{}, &ErrIDToken{Reason: cleanVerifyError(err)}
	}
	if checkNonce && (nonce == "" || idt.Nonce != nonce) {
		return Tokens{}, &ErrIDToken{Reason: "the nonce does not match the one sent with the sign-in request"}
	}
	return Tokens{IDToken: raw, RefreshToken: tok.RefreshToken, Expiry: idt.Expiry}, nil
}

// cleanVerifyError drops anything go-oidc might echo from the token.
func cleanVerifyError(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "signature"):
		return "the signature does not verify against the issuer's keys"
	case strings.Contains(msg, "audience"):
		return "the audience does not include this client ID"
	case strings.Contains(msg, "different provider"):
		return "the issuer claim does not match the configured issuer"
	case strings.Contains(msg, "expired"):
		return "the token has expired"
	case strings.Contains(msg, "malformed"):
		return "the token is malformed"
	}
	return "verification failed"
}

func classifyTokenError(err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		if re.Response != nil && re.Response.StatusCode >= 500 {
			return fmt.Errorf("%w: the token endpoint answered HTTP %d", ErrIssuerUnavailable, re.Response.StatusCode)
		}
		pe := &ProviderError{Code: re.ErrorCode, Description: re.ErrorDescription}
		if re.Response != nil {
			pe.Status = re.Response.StatusCode
		}
		if pe.Code == "" {
			pe.Code = "invalid_request"
		}
		return pe
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("%w: %w", ErrIssuerUnavailable, err)
}
