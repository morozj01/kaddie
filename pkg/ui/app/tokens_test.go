package app_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestUT4_TokensNeverAppearInLogsMetricsOrErrorBodies(t *testing.T) {
	const (
		kubeToken   = "kube-token-SENTINEL-1a2b3c"
		badToken    = "revoked-token-SENTINEL-4d5e6f"
		refreshTok  = "refresh-token-SENTINEL-7a8b9c"
		forged      = "forged-assertion-SENTINEL"
		codeValue   = "authorization-code-SENTINEL-0z9y"
		verifierVal = "pkce-verifier-SENTINEL-0123456789-abcdefgh"
		secretValue = "client-secret-SENTINEL-hush"
	)
	secretFile := t.TempDir() + "/clientSecret"
	writeFile(t, secretFile, secretValue)
	r := newRig(t, rigOpts{secretFile: secretFile, clientErrors: true})
	r.Kube.register(kubeToken, alice)
	uiToken := r.WriteSessionsToken("kaddie-sessions", "ui-token-SENTINEL")
	idToken, refresh := r.Login("alice@example.com")
	r.Kube.register(idToken, alice)

	var bodies []string
	var headers []http.Header
	do := func(method, path, body string, hdr ...string) {
		resp, b := r.Do(method, path, body, hdr...)
		bodies = append(bodies, b)
		headers = append(headers, resp.Header)
	}
	bearer := "Authorization: Bearer " + kubeToken
	bad := "Authorization: Bearer " + badToken

	do("GET", "/api/whoami", "", bearer)
	do("GET", "/api/whoami", "", bad)
	do("GET", "/api/whoami", "", "Authorization: Bearer "+idToken)
	do("GET", "/api/k8s/api/v1/namespaces", "", bearer)
	do("GET", "/api/k8s/api/v1/namespaces", "", bad)
	do("GET", "/api/k8s/api/v1/namespaces/default/pods/forbidden", "", bearer)
	do("GET", "/api/k8s/api/v1/namespaces/x/pods/p/exec", "", bearer)
	do("GET", "/api/k8s/api/v1/namespaces", "", bearer, "Impersonate-User: "+badToken)
	do("GET", "/api/sessions", "", bearer, "Kaddie-Assertion: "+forged)
	do("GET", "/api/sessions", "", bad)
	do("POST", "/api/auth/callback", `{"code":"`+codeValue+`","codeVerifier":"`+verifierVal+`","redirectURI":"https://ui.example.com/cb","nonce":"n"}`)
	do("POST", "/api/auth/refresh", `{"refreshToken":"`+refreshTok+`"}`)
	do("POST", "/api/auth/refresh", `{"refreshToken":"`+refresh+`"}`)
	do("POST", "/api/auth/logout", `{"idToken":"`+idToken+`","postLogoutRedirectURI":"https://ui.example.com/"}`)
	do("POST", "/api/client-errors", `{"message":"oops `+idToken+`","stack":"s `+idToken+`","route":"/"}`)

	r.Sessions.reject.Store(true)
	do("GET", "/api/sessions", "", bearer)
	r.Sessions.reject.Store(false)

	r.Sessions.down.down.Store(true)
	do("GET", "/api/sessions", "", bearer)
	r.Kube.down.down.Store(true)
	do("GET", "/api/k8s/api/v1/namespaces", "", bearer)
	r.Kube.register("fresh-"+kubeToken, alice)
	do("GET", "/api/whoami", "", "Authorization: Bearer fresh-"+kubeToken)
	r.issuerUp.down.Store(true)
	do("POST", "/api/auth/callback", `{"code":"`+codeValue+`","codeVerifier":"`+verifierVal+`","redirectURI":"https://ui.example.com/cb","nonce":"n"}`)
	do("POST", "/api/auth/refresh", `{"refreshToken":"`+refresh+`"}`)

	logs, metrics := r.Logs.String(), r.MetricsText()
	if !strings.Contains(logs, `"route"`) || !strings.Contains(metrics, "kaddie_ui_requests_total") {
		t.Fatal("nothing was logged or counted")
	}
	secrets := []string{
		kubeToken, badToken, refreshTok, refresh, idToken, forged, codeValue, verifierVal, secretValue, uiToken,
		strings.Split(uiToken, ".")[1],
		"Bearer ", "Authorization", "Kaddie-Assertion",
	}
	for _, s := range secrets {
		if strings.Contains(logs, s) {
			t.Errorf("the log holds %q", s)
		}
		if strings.Contains(metrics, s) {
			t.Errorf("the metrics hold %q", s)
		}
	}
	for i, b := range bodies {
		for _, s := range []string{kubeToken, badToken, refreshTok, forged, codeValue, verifierVal, secretValue, uiToken} {
			if strings.Contains(b, s) {
				t.Errorf("response %d body holds %q: %s", i, s, b)
			}
		}
	}
	for i, h := range headers {
		for k, v := range h {
			for _, s := range []string{kubeToken, badToken, uiToken} {
				if strings.Contains(strings.Join(v, ","), s) {
					t.Errorf("response %d header %s holds a token", i, k)
				}
			}
		}
	}
}
