package app_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kauthn "github.com/kaddieorg/kaddie/pkg/authn"
)

var alice = kauthn.Identity{
	Username: "oidc:alice@example.com", UID: "uid-alice",
	Groups: []string{"oidc:devs", "oidc:sre", "system:authenticated"},
	Extra:  map[string][]string{"authentication.kubernetes.io/credential-id": {"JTI=abc"}},
}

func TestOIDC_SignInExchangesTheCodeAndVerifiesTheIDToken(t *testing.T) {
	r := newRig(t, rigOpts{})
	idToken, refresh := r.Login("alice@example.com")
	if strings.Count(idToken, ".") != 2 || refresh == "" {
		t.Fatalf("idToken %q refreshToken %q", idToken, refresh)
	}

	resp, body := r.Do("GET", "/api/config", "")
	var cfg map[string]any
	if err := json.Unmarshal([]byte(body), &cfg); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/config = %d %s", resp.StatusCode, body)
	}
	if cfg["authorizationEndpoint"] != r.IssuerS.URL+"/authorize" || cfg["endSession"] != true {
		t.Errorf("/api/config = %v, want the issuer's authorization endpoint and endSession true", cfg)
	}

	r.Kube.register(idToken, alice)
	resp, body = r.Do("GET", "/api/whoami", "", "Authorization: Bearer "+idToken)
	var got kauthn.Identity
	if err := json.Unmarshal([]byte(body), &got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/whoami = %d %s", resp.StatusCode, body)
	}
	if got.Username != alice.Username || got.UID != alice.UID || strings.Join(got.Groups, ",") != strings.Join(alice.Groups, ",") || len(got.Extra) != 1 {
		t.Errorf("whoami = %+v, want %+v", got, alice)
	}
}

func TestOIDC_CallbackShowsTheProvidersError(t *testing.T) {
	r := newRig(t, rigOpts{})
	code, _, nonce, redirect := r.authorize("alice@example.com")
	resp, body := r.Do("POST", "/api/auth/callback", `{"code":"`+code+`","codeVerifier":"not-the-verifier-0123456789-abcdefghij","redirectURI":"`+redirect+`","nonce":"`+nonce+`"}`)
	if resp.StatusCode != http.StatusBadRequest || errCode(body) != "SignInFailed" || !strings.Contains(body, "invalid_grant") {
		t.Errorf("callback with a wrong PKCE verifier = %d %s, want 400 SignInFailed naming the provider's invalid_grant", resp.StatusCode, body)
	}
	if !strings.Contains(r.MetricsText(), `kaddie_ui_auth_total{outcome="SignInFailed"} 1`) {
		t.Error("SignInFailed is not counted")
	}
}

func TestOIDC_CallbackRefusesAnIDTokenWithTheWrongNonce(t *testing.T) {
	r := newRig(t, rigOpts{})
	code, verifier, _, redirect := r.authorize("alice@example.com")
	resp, body := r.Do("POST", "/api/auth/callback", `{"code":"`+code+`","codeVerifier":"`+verifier+`","redirectURI":"`+redirect+`","nonce":"another-nonce"}`)
	if resp.StatusCode != http.StatusBadRequest || errCode(body) != "SignInFailed" || !strings.Contains(body, "nonce") {
		t.Errorf("callback with a wrong nonce = %d %s", resp.StatusCode, body)
	}
}

func TestOIDC_CallbackRefusesAnExpiredIDToken(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.Issuer.SetOptions(false, "", time.Millisecond)
	code, verifier, nonce, redirect := r.authorize("alice@example.com")
	time.Sleep(20 * time.Millisecond)
	resp, body := r.Do("POST", "/api/auth/callback", `{"code":"`+code+`","codeVerifier":"`+verifier+`","redirectURI":"`+redirect+`","nonce":"`+nonce+`"}`)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "expired") {
		t.Errorf("callback with an expired ID token = %d %s", resp.StatusCode, body)
	}
}

func TestOIDC_CallbackRejectsIncompleteBodies(t *testing.T) {
	r := newRig(t, rigOpts{})
	for _, body := range []string{`{}`, `not json`, `{"code":"c","codeVerifier":"v","redirectURI":"r"}`} {
		resp, got := r.Do("POST", "/api/auth/callback", body)
		if resp.StatusCode != http.StatusBadRequest || errCode(got) != "BadRequest" {
			t.Errorf("callback %q = %d %s, want 400 BadRequest", body, resp.StatusCode, got)
		}
	}
}

func TestOIDC_RefreshRotatesAndFailsClosedWhenRevoked(t *testing.T) {
	r := newRig(t, rigOpts{})
	_, refresh := r.Login("alice@example.com")

	resp, body := r.Do("POST", "/api/auth/refresh", `{"refreshToken":"`+refresh+`"}`)
	var out struct {
		IDToken      string `json:"idToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresAt    int64  `json:"expiresAt"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh = %d %s", resp.StatusCode, body)
	}
	if out.IDToken == "" || out.RefreshToken == "" || out.RefreshToken == refresh || out.ExpiresAt <= time.Now().Unix() {
		t.Errorf("refresh result %+v: want a new ID token, a rotated refresh token and a future expiry", out)
	}

	resp, body = r.Do("POST", "/api/auth/refresh", `{"refreshToken":"`+refresh+`"}`)
	if resp.StatusCode != http.StatusUnauthorized || errCode(body) != "Unauthenticated" || !strings.Contains(body, "invalid_grant") {
		t.Errorf("refresh with a used token = %d %s, want 401 Unauthenticated naming invalid_grant", resp.StatusCode, body)
	}
}

func TestOIDC_SignOutEndsTheProviderSession(t *testing.T) {
	r := newRig(t, rigOpts{})
	idToken, refresh := r.Login("alice@example.com")

	resp, body := r.Do("POST", "/api/auth/logout", `{"idToken":"`+idToken+`","postLogoutRedirectURI":"https://ui.example.com/"}`)
	var out struct {
		EndSessionURL string `json:"endSessionURL"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || resp.StatusCode != http.StatusOK || out.EndSessionURL == "" {
		t.Fatalf("logout = %d %s", resp.StatusCode, body)
	}
	u, err := url.Parse(out.EndSessionURL)
	if err != nil || u.Scheme+"://"+u.Host+u.Path != r.IssuerS.URL+"/logout" {
		t.Fatalf("end session URL %q is not the issuer's end_session_endpoint", out.EndSessionURL)
	}
	if u.Query().Get("client_id") != "kaddie-ui" || u.Query().Get("post_logout_redirect_uri") != "https://ui.example.com/" {
		t.Errorf("end session query = %v", u.Query())
	}
	if strings.Contains(out.EndSessionURL, idToken) || strings.Contains(out.EndSessionURL, "id_token_hint") {
		t.Error("the ID token, which is the viewer's kube token, is in the URL")
	}

	noFollow := &http.Client{
		Transport:     r.IssuerS.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	end, err := noFollow.Get(out.EndSessionURL)
	if err != nil {
		t.Fatal(err)
	}
	end.Body.Close()
	if end.StatusCode != http.StatusFound || r.Issuer.EndSessions() != 1 {
		t.Fatalf("issuer end session = %d, calls %d", end.StatusCode, r.Issuer.EndSessions())
	}
	if resp, _ := r.Do("POST", "/api/auth/refresh", `{"refreshToken":"`+refresh+`"}`); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a refresh token outlived the provider session: %d", resp.StatusCode)
	}
	if !strings.Contains(r.MetricsText(), `kaddie_ui_auth_total{outcome="SignedOut"} 1`) {
		t.Error("SignedOut is not counted")
	}
}

func TestOIDC_SignOutWithoutAnEndSessionEndpointClearsLocalStateOnly(t *testing.T) {
	r := newRig(t, rigOpts{noEndSession: true})
	_, body := r.Do("GET", "/api/config", "")
	var cfg map[string]any
	_ = json.Unmarshal([]byte(body), &cfg)
	if cfg["endSession"] != false {
		t.Errorf("endSession = %v, want false", cfg["endSession"])
	}
	resp, body := r.Do("POST", "/api/auth/logout", `{"postLogoutRedirectURI":"https://ui.example.com/"}`)
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "endSessionURL") {
		t.Errorf("logout = %d %s, want 200 without an endSessionURL", resp.StatusCode, body)
	}
	if r.Issuer.EndSessions() != 0 {
		t.Error("the issuer was told to end a session it has no endpoint for")
	}
}

func TestOIDC_ClientErrorEndpointIsOffByDefault(t *testing.T) {
	r := newRig(t, rigOpts{})
	resp, body := r.Do("POST", "/api/client-errors", `{"message":"boom-marker","stack":"at stack-marker","route":"/sessions"}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("clientErrorReporting false answered %d %s, want 404", resp.StatusCode, body)
	}
	for _, m := range []string{"boom-marker", "stack-marker"} {
		if strings.Contains(r.Logs.String(), m) {
			t.Errorf("the log holds %q although the endpoint is off", m)
		}
	}
}

func TestOIDC_ClientErrorEndpointLogsMessageStackAndRouteOnly(t *testing.T) {
	r := newRig(t, rigOpts{clientErrors: true})
	jwt := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJhbGljZSJ9.c2lnbmF0dXJl"
	resp, _ := r.Do("POST", "/api/client-errors",
		`{"message":"boom-marker `+jwt+`","stack":"at stack-marker (app.js:1)","route":"/sessions/s1?code=query-secret#frag","userAgent":"extra-field-marker"}`,
		"Authorization: Bearer header-token-marker")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("answered %d, want 204", resp.StatusCode)
	}
	var line map[string]any
	for _, l := range r.logLines() {
		if l["msg"] == "client error" {
			line = l
		}
	}
	if line == nil {
		t.Fatalf("no client error line in:\n%s", r.Logs.String())
	}
	if !strings.Contains(line["message"].(string), "boom-marker") || !strings.Contains(line["stack"].(string), "stack-marker") || line["route"] != "/sessions/s1" {
		t.Errorf("logged %v, want the message, the stack and the route without query or fragment", line)
	}
	for _, leak := range []string{jwt, "query-secret", "extra-field-marker", "header-token-marker"} {
		if strings.Contains(r.Logs.String(), leak) {
			t.Errorf("the log holds %q", leak)
		}
	}
}

func TestOIDC_MissingClientSecretIsNamedAndKeepsThePodUnready(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "oidc", "clientSecret")
	r := newRig(t, rigOpts{secretFile: secret})
	if got := r.Ready(); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz = %d with the client secret file missing, want 503", got)
	}
	var line map[string]any
	for _, l := range r.logLines() {
		if l["check"] == "oidc-client-secret" {
			line = l
		}
	}
	if line == nil {
		t.Fatalf("no line for the client secret check in:\n%s", r.Logs.String())
	}
	problem, fix := line["problem"].(string), line["fix"].(string)
	if !strings.Contains(problem, secret) || !strings.Contains(problem, "kaddie-ui-oidc") || !strings.Contains(fix, "kubectl -n kaddie-system create secret generic kaddie-ui-oidc") {
		t.Errorf("problem %q fix %q: want the file, the Secret name and the create command", problem, fix)
	}
	if err := os.MkdirAll(filepath.Dir(secret), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := r.Ready(); got != http.StatusOK {
		t.Errorf("/readyz = %d once the Secret is mounted, want 200", got)
	}
}

func TestOIDC_ConfidentialClientPresentsItsSecretFromTheFile(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "clientSecret")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, rigOpts{secretFile: secret})
	r.Issuer.SetOptions(false, "s3cret", 0)
	r.Login("alice@example.com")

	if err := os.WriteFile(secret, []byte("rotated-wrong"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, verifier, nonce, redirect := r.authorize("alice@example.com")
	resp, body := r.Do("POST", "/api/auth/callback", `{"code":"`+code+`","codeVerifier":"`+verifier+`","redirectURI":"`+redirect+`","nonce":"`+nonce+`"}`)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "invalid_client") {
		t.Errorf("callback with a wrong client secret = %d %s, want the provider's invalid_client", resp.StatusCode, body)
	}
	if strings.Contains(body, "rotated-wrong") || strings.Contains(r.Logs.String(), "rotated-wrong") {
		t.Error("the client secret leaked")
	}
}
