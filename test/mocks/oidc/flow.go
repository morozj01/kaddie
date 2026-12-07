package oidc

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// User is who /authorize signs in. A login_hint equal to Subject or Email
// selects it; an unknown login_hint signs in a user of that name with no
// groups.
type User struct {
	Subject string
	Email   string
	Groups  []string
}

type flowState struct {
	mu          sync.Mutex
	users       map[string]User
	defaultUser string
	codes       map[string]authCode
	refresh     map[string]refreshGrant
	endSessions int

	noEndSession bool
	clientSecret string
	idTokenTTL   time.Duration
}

type authCode struct {
	user        User
	clientID    string
	redirectURI string
	challenge   string
	nonce       string
	expires     time.Time
}

type refreshGrant struct {
	user     User
	clientID string
}

func (i *Issuer) flow() *flowState {
	i.flowOnce.Do(func() {
		i.fs = &flowState{users: map[string]User{}, codes: map[string]authCode{}, refresh: map[string]refreshGrant{}}
	})
	return i.fs
}

// AddUser registers a user for /authorize.
func (i *Issuer) AddUser(u User) {
	f := i.flow()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[u.Subject] = u
	if u.Email != "" {
		f.users[u.Email] = u
	}
}

// SetDefaultUser names the login_hint /authorize uses when the request has
// none.
func (i *Issuer) SetDefaultUser(hint string) {
	f := i.flow()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.defaultUser = hint
}

// SetOptions applies the flow's options before serving.
func (i *Issuer) SetOptions(noEndSession bool, clientSecret string, idTokenTTL time.Duration) {
	f := i.flow()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noEndSession, f.clientSecret, f.idTokenTTL = noEndSession, clientSecret, idTokenTTL
}

// EndSessions is how many times the end-session endpoint has been called.
func (i *Issuer) EndSessions() int {
	f := i.flow()
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.endSessions
}

func (i *Issuer) hasEndSession() bool {
	f := i.flow()
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.noEndSession
}

func (i *Issuer) authorize(w http.ResponseWriter, r *http.Request) {
	f := i.flow()
	q := r.URL.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Scheme == "" || redirect.Host == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "redirect_uri must be an absolute URL")
		return
	}
	if q.Get("response_type") != "code" {
		oauthError(w, http.StatusBadRequest, "unsupported_response_type", "only response_type=code is supported")
		return
	}
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "PKCE with code_challenge_method=S256 is required")
		return
	}
	if q.Get("client_id") == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "client_id is required")
		return
	}
	f.mu.Lock()
	hint := q.Get("login_hint")
	if hint == "" {
		hint = f.defaultUser
	}
	user, known := f.users[hint]
	f.mu.Unlock()
	if hint == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "login_hint names the user to sign in")
		return
	}
	if !known {
		user = User{Subject: hint}
		if strings.Contains(hint, "@") {
			user.Email = hint
		}
	}
	if g := q.Get("mock_groups"); g != "" {
		user.Groups = strings.Split(g, ",")
	}
	code := randomString()
	f.mu.Lock()
	f.codes[code] = authCode{
		user: user, clientID: q.Get("client_id"), redirectURI: q.Get("redirect_uri"),
		challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), expires: i.now().Add(time.Minute),
	}
	f.mu.Unlock()
	rq := redirect.Query()
	rq.Set("code", code)
	if s := q.Get("state"); s != "" {
		rq.Set("state", s)
	}
	redirect.RawQuery = rq.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (i *Issuer) token(w http.ResponseWriter, r *http.Request) {
	f := i.flow()
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body is not form-encoded")
		return
	}
	clientID := r.PostForm.Get("client_id")
	secret := r.PostForm.Get("client_secret")
	if id, s, ok := r.BasicAuth(); ok {
		clientID, secret = id, s
	}
	f.mu.Lock()
	want := f.clientSecret
	f.mu.Unlock()
	if want != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(want)) != 1 {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "the client secret is missing or wrong")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		i.codeGrant(w, r, clientID)
	case "refresh_token":
		i.refreshGrant(w, r, clientID)
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "authorization_code and refresh_token are supported")
	}
}

func (i *Issuer) codeGrant(w http.ResponseWriter, r *http.Request, clientID string) {
	f := i.flow()
	f.mu.Lock()
	c, ok := f.codes[r.PostForm.Get("code")]
	delete(f.codes, r.PostForm.Get("code")) // single use, even when the rest fails
	f.mu.Unlock()
	switch {
	case !ok || i.now().After(c.expires):
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the authorization code is unknown, used or expired")
		return
	case c.clientID != clientID:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the code was issued to another client")
		return
	case c.redirectURI != r.PostForm.Get("redirect_uri"):
		oauthError(w, http.StatusBadRequest, "invalid_grant", "redirect_uri differs from the authorization request")
		return
	}
	verifier := r.PostForm.Get("code_verifier")
	sum := sha256.Sum256([]byte(verifier))
	if verifier == "" || subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(c.challenge)) != 1 {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "code_verifier does not match the code_challenge")
		return
	}
	i.issue(w, c.user, clientID, c.nonce)
}

func (i *Issuer) refreshGrant(w http.ResponseWriter, r *http.Request, clientID string) {
	f := i.flow()
	rt := r.PostForm.Get("refresh_token")
	f.mu.Lock()
	g, ok := f.refresh[rt]
	delete(f.refresh, rt)
	f.mu.Unlock()
	if !ok || g.clientID != clientID {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the refresh token is unknown, used or revoked")
		return
	}
	i.issue(w, g.user, clientID, "")
}

func (i *Issuer) issue(w http.ResponseWriter, u User, clientID, nonce string) {
	f := i.flow()
	f.mu.Lock()
	ttl := f.idTokenTTL
	f.mu.Unlock()
	now := i.now()
	if ttl <= 0 {
		ttl = time.Hour
	}
	claims := map[string]any{
		"iss": i.URL, "sub": u.Subject, "aud": clientID,
		"iat": now.Unix(), "nbf": now.Add(-time.Minute).Unix(), "exp": now.Add(ttl).Unix(), "auth_time": now.Unix(),
	}
	if u.Email != "" {
		claims["email"], claims["email_verified"] = u.Email, true
	}
	if len(u.Groups) > 0 {
		claims["groups"] = u.Groups
	}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	idToken, err := i.sign(claims)
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	rt := randomString()
	f.mu.Lock()
	f.refresh[rt] = refreshGrant{user: u, clientID: clientID}
	f.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{
		"access_token": randomString(), "token_type": "Bearer", "expires_in": int(ttl.Seconds()),
		"id_token": idToken, "refresh_token": rt, "scope": "openid",
	})
}

func (i *Issuer) endSession(w http.ResponseWriter, r *http.Request) {
	f := i.flow()
	q := r.URL.Query()
	f.mu.Lock()
	f.endSessions++
	for rt, g := range f.refresh {
		if clientID := q.Get("client_id"); clientID == "" || g.clientID == clientID {
			delete(f.refresh, rt)
		}
	}
	f.mu.Unlock()
	if to := q.Get("post_logout_redirect_uri"); to != "" {
		if u, err := url.Parse(to); err == nil && u.Scheme != "" && u.Host != "" {
			if s := q.Get("state"); s != "" {
				uq := u.Query()
				uq.Set("state", s)
				u.RawQuery = uq.Encode()
			}
			http.Redirect(w, r, u.String(), http.StatusFound)
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("signed out\n"))
}

func (i *Issuer) discovery() map[string]any {
	d := map[string]any{
		"issuer":                                i.URL,
		"jwks_uri":                              i.URL + "/keys",
		"authorization_endpoint":                i.URL + "/authorize",
		"token_endpoint":                        i.URL + "/token",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post", "none"},
	}
	if i.hasEndSession() {
		d["end_session_endpoint"] = i.URL + "/logout"
	}
	return d
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": description})
}

func randomString() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b64(b)
}
