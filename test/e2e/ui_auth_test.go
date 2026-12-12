//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/test/mocks/oidc"
)

// unverifiedClaims decodes the token's payload without checking its signature.
func unverifiedClaims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %.20s", token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func claimHasAudience(c map[string]any, aud string) bool {
	switch a := c["aud"].(type) {
	case string:
		return a == aud
	case []any:
		for _, v := range a {
			if v == aud {
				return true
			}
		}
	}
	return false
}

func shortToken(t *testing.T, ttl int) string {
	t.Helper()
	body, _ := json.Marshal(oidc.TokenRequest{Subject: operatorEmail, Email: operatorEmail, Groups: []string{"e2e-operators"}, Audience: oidcInfo.ClientID, TTLSeconds: ttl})
	resp, err := oidcHTTP(t).Post(oidcInfo.HostURL+oidc.TokenPath, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tr oidc.TokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil || tr.IDToken == "" {
		t.Fatalf("minting a short token: %d %v", resp.StatusCode, err)
	}
	return tr.IDToken
}

func TestUT2_UT3_UT4_UT5_T21_SignInTokensAndAssertions(t *testing.T) {
	st := installUIStack(t)
	cap := st.installCapture(t)
	st.mock.push(t, textStep("Nothing to report."))

	st.withSessionsCapture(t, cap, func() {
		signed := st.signIn(t, operatorEmail)
		tok := signed.IDToken
		if signed.RefreshToken == "" {
			t.Fatal("the issuer returned no refresh token")
		}
		whoami := func() (username string, groups []string) {
			code, body, _ := st.call(t, tok, http.MethodGet, "/api/whoami", nil)
			var w struct {
				Username string
				Groups   []string
			}
			if code != http.StatusOK || json.Unmarshal(body, &w) != nil {
				t.Fatalf("whoami: %d %s", code, body)
			}
			return w.Username, w.Groups
		}
		username, groups := whoami()

		var errorBodies []string
		note := func(code int, body []byte) {
			if code >= 400 {
				errorBodies = append(errorBodies, string(body))
			}
		}

		forged, _ := authn.EncodeAssertion(authn.Identity{Username: "oidc:forged@example.com", Groups: []string{"system:masters"}, Extra: map[string][]string{}})
		code, body, _ := st.call(t, tok, http.MethodPost, "/api/sessions", map[string]string{"message": "Is everything fine?", "clientRequestId": "ut5-" + randomB64(t, 6)},
			authn.AssertionHeader, forged)
		if code != http.StatusCreated {
			t.Fatalf("start a session: %d %s", code, body)
		}
		var started struct{ SessionID string }
		_ = json.Unmarshal(body, &started)
		if code, body, _ := st.call(t, tok, http.MethodGet, "/api/sessions", nil, authn.AssertionHeader, forged); code != http.StatusOK {
			t.Fatalf("list sessions: %d %s", code, body)
		}
		code, body, _ = st.call(t, tok, http.MethodGet, "/api/sessions/"+started.SessionID, nil)
		var one struct{ Summary session.Summary }
		if code != http.StatusOK || json.Unmarshal(body, &one) != nil {
			t.Fatalf("get the session: %d %s", code, body)
		}
		if code, body, _ := st.call(t, tok, http.MethodPost, "/api/sessions/"+started.SessionID+"/messages", map[string]string{"text": "And the web deployment?", "clientRequestId": "ut5-" + randomB64(t, 6)}); code >= 300 {
			note(code, body)
			t.Fatalf("post a message: %d %s", code, body)
		}
		followFor(t, st, tok, "/api/sessions/"+started.SessionID+"/follow", 3*time.Second)
		if code, body, _ := st.call(t, tok, http.MethodGet, "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs", nil); code != http.StatusOK {
			t.Fatalf("a kube read: %d %s", code, body)
		}

		t.Run("UT2 UT5 kaddie-sessions gets kaddie-ui's token and the assertion, never the kube token", func(t *testing.T) {
			reqs := cap.requests(t)
			if len(reqs) < 5 {
				t.Fatalf("the proxy captured %d requests, want the session calls (at least 5)", len(reqs))
			}
			for _, r := range reqs {
				where := r.Method + " " + r.Path
				if strings.HasPrefix(r.Path, "/api/k8s") || strings.Contains(r.Path, "sreconfigs") {
					t.Errorf("%s: a kube route reached kaddie-sessions", where)
				}
				auth := r.Header["Authorization"]
				if len(auth) != 1 || !strings.HasPrefix(auth[0], "Bearer ") {
					t.Errorf("%s: Authorization = %v", where, auth)
					continue
				}
				bearer := strings.TrimPrefix(auth[0], "Bearer ")
				c := unverifiedClaims(t, bearer)
				if c["sub"] != uiSA || !claimHasAudience(c, "kaddie-sessions") {
					t.Errorf("%s: token is for sub %v aud %v, want kaddie-ui's kaddie-sessions token", where, c["sub"], c["aud"])
				}
				for name, vals := range r.Header {
					for _, v := range vals {
						for what, secret := range map[string]string{"the kube token": tok, "the refresh token": signed.RefreshToken} {
							if strings.Contains(v, secret) {
								t.Errorf("%s: header %s carries %s", where, name, what)
							}
						}
					}
				}
				asserts := r.Header[authn.AssertionHeader]
				if len(asserts) != 1 {
					t.Errorf("%s: %d assertion headers, want 1", where, len(asserts))
					continue
				}
				id, err := authn.DecodeAssertion(asserts[0])
				if err != nil {
					t.Errorf("%s: assertion: %v", where, err)
					continue
				}
				if id.Username != username || !containsAll(id.Groups, groups) {
					t.Errorf("%s: assertion %s %v, want what SelfSubjectReview gave: %s %v", where, id.Username, id.Groups, username, groups)
				}
			}
			raw, _ := json.Marshal(reqs)
			if strings.Contains(string(raw), forged) || strings.Contains(string(raw), "forged@example.com") {
				t.Error("an assertion the browser sent reached kaddie-sessions")
			}
			if one.Summary.RequestedBy != username {
				t.Errorf("the session's requestedBy = %q, want %q", one.Summary.RequestedBy, username)
			}
		})

		t.Run("UT3 the identity kaddie-ui shows, kaddie-sessions records and the audit log holds is one", func(t *testing.T) {
			ev := auditEvents(t, func(e auditEvent) bool {
				return e.Verb == "list" && e.ObjectRef != nil && e.ObjectRef.Resource == "sreconfigs" && strings.HasPrefix(e.UserAgent, "kaddie-ui/") && e.User.Username == username
			}, 1)
			if len(ev) == 0 {
				t.Fatalf("the audit log has no kaddie-ui read by %q", username)
			}
			e := ev[len(ev)-1]
			if !containsAll(e.User.Groups, groups) {
				t.Errorf("audit groups %v, whoami groups %v", e.User.Groups, groups)
			}
			if e.ImpersonatedUser != nil {
				t.Errorf("the read is an impersonation of %s", e.ImpersonatedUser.Username)
			}
			if one.Summary.RequestedBy != e.User.Username {
				t.Errorf("kaddie-sessions recorded %q, the audit log has %q", one.Summary.RequestedBy, e.User.Username)
			}
		})

		t.Run("UT5 an expired kube token is refused and nothing is sent to kaddie-sessions", func(t *testing.T) {
			short := shortToken(t, 1)
			time.Sleep(3 * time.Second)
			before := len(cap.requests(t))
			for _, path := range []string{"/api/sessions", "/api/sessions/" + started.SessionID} {
				code, body, _ := st.call(t, short, http.MethodGet, path, nil)
				note(code, body)
				var env struct{ Error struct{ Code string } }
				_ = json.Unmarshal(body, &env)
				if code != http.StatusUnauthorized || env.Error.Code != "Unauthenticated" {
					t.Errorf("GET %s with an expired token = %d %s, want 401 Unauthenticated", path, code, body)
				}
			}
			code, body, _ := st.call(t, short, http.MethodPost, "/api/sessions", map[string]string{"message": "late", "clientRequestId": "late-" + randomB64(t, 6)})
			note(code, body)
			if code != http.StatusUnauthorized {
				t.Errorf("POST /api/sessions with an expired token = %d %s", code, body)
			}
			if after := len(cap.requests(t)); after != before {
				t.Errorf("%d requests reached kaddie-sessions for an expired token", after-before)
			}
			code, body, _ = st.call(t, tok+"x", http.MethodGet, "/api/sessions", nil)
			note(code, body)
			if code != http.StatusUnauthorized {
				t.Errorf("a tampered token = %d %s, want 401", code, body)
			}
			if code, body, _ = st.call(t, "", http.MethodGet, "/api/sessions", nil); code != http.StatusUnauthorized {
				t.Errorf("no token = %d %s, want 401", code, body)
			} else {
				note(code, body)
			}
		})

		t.Run("UT4 T21 tokens are in no log, metric or error body", func(t *testing.T) {
			c := st.authorizeCode(t, operatorEmail)
			code, body, _ := st.call(t, "", http.MethodPost, "/api/auth/callback", map[string]string{"code": c.code, "codeVerifier": "wrong-verifier-" + randomB64(t, 24), "redirectURI": c.redirect, "nonce": c.nonce})
			note(code, body)
			if code < 400 {
				t.Errorf("a callback with the wrong PKCE verifier answered %d", code)
			}
			code, body, _ = st.call(t, "", http.MethodPost, "/api/auth/refresh", map[string]string{"refreshToken": "not-a-refresh-token-" + randomB64(t, 8)})
			note(code, body)
			if code < 400 {
				t.Errorf("refreshing with a bogus token answered %d", code)
			}
			secrets := map[string]string{
				"the kube token": tok, "its signature": strings.Split(tok, ".")[2], "the refresh token": signed.RefreshToken,
				"a PKCE verifier": c.verifier, "an authorization code": c.code,
			}
			logs, metrics := uiLogs(t), uiMetrics(t)
			for what, secret := range secrets {
				if len(secret) < 12 {
					continue
				}
				if strings.Contains(logs, secret) {
					t.Errorf("kaddie-ui's log holds %s", what)
				}
				if strings.Contains(metrics, secret) {
					t.Errorf("kaddie-ui's metrics hold %s", what)
				}
				for _, b := range errorBodies {
					if strings.Contains(b, secret) {
						t.Errorf("an error body holds %s: %.200s", what, b)
					}
				}
			}
			if len(errorBodies) < 6 {
				t.Errorf("only %d error bodies were collected", len(errorBodies))
			}
			if !strings.Contains(metrics, "kaddie_ui_") {
				t.Error("scraped no kaddie-ui metrics")
			}
			for _, label := range []string{`username=`, `user=`, `email=`} {
				if strings.Contains(metrics, label) {
					t.Errorf("a metric has a %s label", label)
				}
			}
		})

		t.Run("UT2 UT4 the browser: sign-in, storage, CSP, sign-out", func(t *testing.T) {
			st.playwright(t, "e2e/auth.spec.ts")
		})
	})
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		found := false
		for _, h := range have {
			found = found || h == w
		}
		if !found {
			return false
		}
	}
	return true
}

func followFor(t *testing.T, st *uiStack, token, path string, d time.Duration) {
	t.Helper()
	cctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, st.url+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")
	res, err := st.httpc.Do(req)
	if err != nil {
		t.Fatalf("follow %s: %v", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("follow %s: %d %s", path, res.StatusCode, b)
	}
	_, _ = io.Copy(io.Discard, res.Body)
}

// TestUT27_CraftedKubeProxyRequestsAreRefused proves ui UT27 on kind: crafted
// requests through /api/k8s are refused with 403 NotAllowed and never reach the
// kube-apiserver (its audit log has no trace of them), while the allowed ones
// still work. The audit log also holds no write by kaddie-ui outside the
// allowlist, which is what detection rule UD4 looks for (the rule itself ships
// with T6.11).
func TestUT27_CraftedKubeProxyRequestsAreRefused(t *testing.T) {
	st := installUIStack(t)
	tok := st.operatorToken(t)
	ns := uiNamespace(t, "e2e-ut27")
	apply(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "keep", Namespace: ns}, Data: map[string]string{"k": "v"}})
	apply(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "token-holder", Namespace: ns}, StringData: map[string]string{"k": "v"}})
	apply(t, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "victim", Namespace: ns}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "registry.invalid/x:1"}}}})

	cm := "/api/k8s/api/v1/namespaces/" + ns + "/configmaps"
	crafted := []struct {
		name, method, path string
		body               string
		header             []string
	}{
		{"exec", http.MethodPost, "/api/k8s/api/v1/namespaces/" + ns + "/pods/victim/exec?command=id&stdout=true", "", nil},
		{"exec by GET", http.MethodGet, "/api/k8s/api/v1/namespaces/" + ns + "/pods/victim/exec?command=id", "", nil},
		{"attach", http.MethodPost, "/api/k8s/api/v1/namespaces/" + ns + "/pods/victim/attach?stdout=true", "", nil},
		{"portforward", http.MethodPost, "/api/k8s/api/v1/namespaces/" + ns + "/pods/victim/portforward", "", nil},
		{"pod proxy", http.MethodGet, "/api/k8s/api/v1/namespaces/" + ns + "/pods/victim/proxy/", "", nil},
		{"deletecollection", http.MethodDelete, cm, "", nil},
		{"deletecollection of pods", http.MethodDelete, "/api/k8s/api/v1/namespaces/" + ns + "/pods", "", nil},
		{"impersonate user", http.MethodGet, "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs", "", []string{"Impersonate-User", "system:admin"}},
		{"impersonate group", http.MethodGet, "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs", "", []string{"Impersonate-Group", "system:masters"}},
		{"write outside the list", http.MethodPost, cm, cmBody(ns, "planted", "x"), nil},
		{"patch outside the list", http.MethodPatch, cm + "/keep", `{"data":{"k":"changed"}}`, []string{"Content-Type", "application/merge-patch+json"}},
		{"delete outside the list", http.MethodDelete, cm + "/keep", "", nil},
		{"write to a workload", http.MethodPost, "/api/k8s/apis/apps/v1/namespaces/" + ns + "/deployments", `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"planted"}}`, nil},
		{"write to RBAC", http.MethodPost, "/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterrolebindings", `{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRoleBinding","metadata":{"name":"ut27-planted"}}`, nil},
		{"write to admission config", http.MethodPost, "/api/k8s/apis/admissionregistration.k8s.io/v1/mutatingwebhookconfigurations", `{"apiVersion":"admissionregistration.k8s.io/v1","kind":"MutatingWebhookConfiguration","metadata":{"name":"ut27-planted"}}`, nil},
		{"a dry run that is not dryRun=All", http.MethodPost, cm + "?dryRun=Maybe", cmBody(ns, "planted2", "x"), nil},
		{"read a secret", http.MethodGet, "/api/k8s/api/v1/namespaces/" + ns + "/secrets/token-holder", "", nil},
		{"list secrets", http.MethodGet, "/api/k8s/api/v1/namespaces/" + ns + "/secrets", "", nil},
		{"escape the prefix", http.MethodGet, "/api/k8s/api/v1/namespaces/" + ns + "/pods/victim/%2e%2e/%2e%2e/secrets/token-holder", "", nil},
		{"pod create by PUT to another group", http.MethodPut, "/api/k8s/api/v1/namespaces/" + ns + "/pods/victim", `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"victim"}}`, nil},
	}
	mark := apiserverNow(t)
	for _, c := range crafted {
		t.Run(c.name, func(t *testing.T) {
			var body any
			if c.body != "" {
				body = rawBody(c.body)
			}
			code, resp, _ := st.call(t, tok, c.method, c.path, body, c.header...)
			var env struct {
				Error struct{ Code, Message string }
			}
			_ = json.Unmarshal(resp, &env)
			if code != http.StatusForbidden || env.Error.Code != "NotAllowed" {
				t.Errorf("%s %s = %d %s, want 403 NotAllowed", c.method, c.path, code, resp)
			}
			if strings.Contains(string(resp), tok) {
				t.Error("the refusal echoes the token")
			}
		})
	}

	t.Run("nothing reached the API server", func(t *testing.T) {
		if got, ok := getConfigMap(t, ns, "keep"); !ok || got.Data["k"] != "v" {
			t.Errorf("ConfigMap keep = %v, %v after the crafted requests", got.Data, ok)
		}
		for _, name := range []string{"planted", "planted2"} {
			if _, ok := getConfigMap(t, ns, name); ok {
				t.Errorf("ConfigMap %s exists", name)
			}
		}
		time.Sleep(3 * time.Second) // the audit log is written asynchronously
		bad := auditEvents(t, func(e auditEvent) bool {
			if e.RequestReceived.Before(mark) || e.ObjectRef == nil || e.ObjectRef.Namespace != ns && e.ObjectRef.Resource != "clusterrolebindings" && e.ObjectRef.Resource != "mutatingwebhookconfigurations" {
				return false
			}
			fromUI := strings.HasPrefix(e.UserAgent, "kaddie-ui/") || e.User.Username == oidcInfo.UsernamePrefix+operatorEmail
			dangerous := e.Verb == "create" || e.Verb == "update" || e.Verb == "patch" || e.Verb == "delete" || e.Verb == "deletecollection" ||
				e.ObjectRef.Subresource == "exec" || e.ObjectRef.Subresource == "attach" || e.ObjectRef.Subresource == "portforward" || e.ObjectRef.Subresource == "proxy" ||
				e.ObjectRef.Resource == "secrets"
			return fromUI && dangerous
		}, 1)
		for _, e := range bad {
			t.Errorf("the audit log shows %s %s/%s %s by %s [%s]", e.Verb, e.ObjectRef.Resource, e.ObjectRef.Subresource, e.ObjectRef.Name, e.User.Username, e.UserAgent)
		}
		imp := auditEvents(t, func(e auditEvent) bool {
			return !e.RequestReceived.Before(mark) && e.ImpersonatedUser != nil && strings.HasPrefix(e.UserAgent, "kaddie-ui/")
		}, 1)
		if len(imp) != 0 {
			t.Errorf("the audit log shows %d impersonated requests from kaddie-ui", len(imp))
		}
	})

	t.Run("allowed requests still pass with the viewer's own token", func(t *testing.T) {
		for _, p := range []string{
			"/api/k8s/api", "/api/k8s/apis", "/api/k8s/apis/kaddie.org/v1alpha1/sreproposals",
			"/api/k8s/api/v1/namespaces/" + ns + "/configmaps/keep",
		} {
			if code, body, _ := st.call(t, tok, http.MethodGet, p, nil); code != http.StatusOK {
				t.Errorf("GET %s = %d %.200s", p, code, body)
			}
		}
		review := `{"apiVersion":"authorization.k8s.io/v1","kind":"SelfSubjectAccessReview","spec":{"resourceAttributes":{"namespace":"` + ns + `","verb":"get","resource":"configmaps"}}}`
		code, body, _ := st.call(t, tok, http.MethodPost, "/api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", rawBody(review))
		if code != http.StatusCreated || !strings.Contains(string(body), `"allowed":true`) {
			t.Errorf("SelfSubjectAccessReview = %d %.200s", code, body)
		}
	})
}
