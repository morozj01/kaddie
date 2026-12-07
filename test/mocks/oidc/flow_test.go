package oidc

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const redirectURI = "https://ui.example.com/callback"

func newFlowServer(t *testing.T) (*Issuer, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(nil)
	t.Cleanup(srv.Close)
	iss, err := New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = iss.Handler()
	return iss, srv
}

func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func authorizeCode(t *testing.T, base string, q url.Values) (code, state string, status int) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(base + "/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		return "", "", resp.StatusCode
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := loc.Scheme + "://" + loc.Host + loc.Path; got != redirectURI {
		t.Fatalf("redirected to %s, want %s", got, redirectURI)
	}
	return loc.Query().Get("code"), loc.Query().Get("state"), resp.StatusCode
}

func authzQuery(verifier string) url.Values {
	return url.Values{
		"response_type": {"code"}, "client_id": {"kaddie-ui"}, "redirect_uri": {redirectURI}, "state": {"st1"},
		"nonce": {"n-0S6"}, "code_challenge": {challengeOf(verifier)}, "code_challenge_method": {"S256"},
		"scope": {"openid email groups"}, "login_hint": {"alice@example.com"},
	}
}

func postToken(t *testing.T, base string, form url.Values, basic ...string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if len(basic) == 2 {
		req.SetBasicAuth(basic[0], basic[1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

func claimsOf(t *testing.T, jwt string) map[string]any {
	t.Helper()
	parts := strings.Split(jwt, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	_ = json.Unmarshal(raw, &c)
	return c
}

func codeForm(code, verifier string) url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI},
		"client_id": {"kaddie-ui"}, "code_verifier": {verifier},
	}
}

func TestAuthorizationCodeFlowWithPKCE(t *testing.T) {
	iss, srv := newFlowServer(t)
	iss.AddUser(User{Subject: "alice@example.com", Email: "alice@example.com", Groups: []string{"devs", "sre"}})
	verifier := "a-long-enough-code-verifier-0123456789"

	code, state, _ := authorizeCode(t, srv.URL, authzQuery(verifier))
	if code == "" || state != "st1" {
		t.Fatalf("code %q state %q", code, state)
	}
	status, body := postToken(t, srv.URL, codeForm(code, verifier))
	if status != http.StatusOK {
		t.Fatalf("token status %d: %v", status, body)
	}
	c := claimsOf(t, body["id_token"].(string))
	if c["sub"] != "alice@example.com" || c["aud"] != "kaddie-ui" || c["nonce"] != "n-0S6" || c["iss"] != srv.URL {
		t.Errorf("claims = %v", c)
	}
	if g, _ := c["groups"].([]any); len(g) != 2 {
		t.Errorf("groups = %v, want the registered user's", c["groups"])
	}
	if body["refresh_token"] == "" {
		t.Error("no refresh token")
	}

	if status, _ := postToken(t, srv.URL, codeForm(code, verifier)); status != http.StatusBadRequest {
		t.Errorf("a used code was accepted: %d", status)
	}
}

func TestTokenEndpointVerifiesPKCEAndTheRequest(t *testing.T) {
	_, srv := newFlowServer(t)
	verifier := "a-long-enough-code-verifier-0123456789"
	for name, mutate := range map[string]func(url.Values){
		"wrong verifier":   func(f url.Values) { f.Set("code_verifier", "another-verifier-0123456789-abcdef") },
		"no verifier":      func(f url.Values) { f.Del("code_verifier") },
		"other redirect":   func(f url.Values) { f.Set("redirect_uri", "https://evil.example.com/cb") },
		"other client":     func(f url.Values) { f.Set("client_id", "someone-else") },
		"unknown grant":    func(f url.Values) { f.Set("grant_type", "password") },
		"unknown code":     func(f url.Values) { f.Set("code", "nope") },
		"unsupported type": func(f url.Values) { f.Set("grant_type", "client_credentials") },
	} {
		t.Run(name, func(t *testing.T) {
			code, _, _ := authorizeCode(t, srv.URL, authzQuery(verifier))
			form := codeForm(code, verifier)
			mutate(form)
			status, body := postToken(t, srv.URL, form)
			if status < 400 {
				t.Fatalf("status %d: %v", status, body)
			}
			if body["error"] == nil {
				t.Errorf("no OAuth error in %v", body)
			}
		})
	}
}

func TestAuthorizeRequiresPKCEAndLoginHint(t *testing.T) {
	_, srv := newFlowServer(t)
	q := authzQuery("v")
	q.Del("code_challenge")
	if _, _, status := authorizeCode(t, srv.URL, q); status != http.StatusBadRequest {
		t.Errorf("no challenge: status %d, want 400", status)
	}
	q = authzQuery("v")
	q.Set("code_challenge_method", "plain")
	if _, _, status := authorizeCode(t, srv.URL, q); status != http.StatusBadRequest {
		t.Errorf("plain challenge: status %d, want 400", status)
	}
	q = authzQuery("v")
	q.Del("login_hint")
	if _, _, status := authorizeCode(t, srv.URL, q); status != http.StatusBadRequest {
		t.Errorf("no login_hint and no default user: status %d, want 400", status)
	}
}

func TestDefaultUserAndUnknownHint(t *testing.T) {
	iss, srv := newFlowServer(t)
	iss.SetDefaultUser("bob@example.com")
	q := authzQuery("verifier-0123456789-abcdefghijkl")
	q.Del("login_hint")
	code, _, _ := authorizeCode(t, srv.URL, q)
	_, body := postToken(t, srv.URL, codeForm(code, "verifier-0123456789-abcdefghijkl"))
	c := claimsOf(t, body["id_token"].(string))
	if c["sub"] != "bob@example.com" || c["email"] != "bob@example.com" {
		t.Errorf("claims = %v, want the default user", c)
	}
}

func TestRefreshTokenGrantRotates(t *testing.T) {
	_, srv := newFlowServer(t)
	verifier := "a-long-enough-code-verifier-0123456789"
	code, _, _ := authorizeCode(t, srv.URL, authzQuery(verifier))
	_, first := postToken(t, srv.URL, codeForm(code, verifier))
	rt := first["refresh_token"].(string)

	refresh := func(rt string) (int, map[string]any) {
		return postToken(t, srv.URL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {"kaddie-ui"}})
	}
	status, second := refresh(rt)
	if status != http.StatusOK {
		t.Fatalf("refresh status %d: %v", status, second)
	}
	if second["refresh_token"] == rt || second["id_token"] == "" {
		t.Errorf("refresh did not rotate or issue an ID token: %v", second)
	}
	if status, _ := refresh(rt); status != http.StatusBadRequest {
		t.Errorf("a rotated refresh token was accepted: %d", status)
	}
}

func TestEndSessionRevokesRefreshTokensAndRedirects(t *testing.T) {
	iss, srv := newFlowServer(t)
	verifier := "a-long-enough-code-verifier-0123456789"
	code, _, _ := authorizeCode(t, srv.URL, authzQuery(verifier))
	_, tokens := postToken(t, srv.URL, codeForm(code, verifier))

	var d map[string]any
	resp, err := http.Get(srv.URL + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(resp.Body).Decode(&d)
	endpoint, _ := d["end_session_endpoint"].(string)
	if endpoint != srv.URL+"/logout" {
		t.Fatalf("end_session_endpoint = %v", d["end_session_endpoint"])
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	out, err := client.Get(endpoint + "?client_id=kaddie-ui&post_logout_redirect_uri=" + url.QueryEscape("https://ui.example.com/"))
	if err != nil {
		t.Fatal(err)
	}
	out.Body.Close()
	if out.StatusCode != http.StatusFound || out.Header.Get("Location") != "https://ui.example.com/" {
		t.Errorf("end session answered %d to %q", out.StatusCode, out.Header.Get("Location"))
	}
	if iss.EndSessions() != 1 {
		t.Errorf("EndSessions = %d, want 1", iss.EndSessions())
	}
	status, _ := postToken(t, srv.URL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokens["refresh_token"].(string)}, "client_id": {"kaddie-ui"}})
	if status != http.StatusBadRequest {
		t.Errorf("a refresh token survived the end of the session: %d", status)
	}
}

func TestNoEndSessionLeavesItOutOfDiscovery(t *testing.T) {
	iss, srv := newFlowServer(t)
	iss.SetOptions(true, "", 0)
	resp, err := http.Get(srv.URL + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var d map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&d)
	if _, ok := d["end_session_endpoint"]; ok {
		t.Errorf("discovery advertises %v", d["end_session_endpoint"])
	}
}

func TestClientSecretIsRequiredWhenConfigured(t *testing.T) {
	iss, srv := newFlowServer(t)
	iss.SetOptions(false, "s3cret", 0)
	verifier := "a-long-enough-code-verifier-0123456789"
	for name, creds := range map[string][]string{"none": nil, "wrong": {"kaddie-ui", "nope"}} {
		code, _, _ := authorizeCode(t, srv.URL, authzQuery(verifier))
		if status, _ := postToken(t, srv.URL, codeForm(code, verifier), creds...); status != http.StatusUnauthorized {
			t.Errorf("%s secret: status %d, want 401", name, status)
		}
	}
	code, _, _ := authorizeCode(t, srv.URL, authzQuery(verifier))
	if status, body := postToken(t, srv.URL, codeForm(code, verifier), "kaddie-ui", "s3cret"); status != http.StatusOK {
		t.Errorf("right secret: status %d: %v", status, body)
	}
}
