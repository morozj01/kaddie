package app_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func (r *rig) failedCheck(check string) map[string]any {
	for _, l := range r.logLines() {
		if l["msg"] == "startup check failed" && l["check"] == check {
			return l
		}
	}
	return nil
}

func TestUT31_EachFailedCheckKeepsThePodUnreadyAndIsLogged(t *testing.T) {
	cases := []struct {
		name, check string
		opts        rigOpts
		breakIt     func(*rig)
		fix         func(*rig)
	}{
		{
			name: "unreachable issuer", check: "oidc-issuer",
			breakIt: func(r *rig) { r.issuerUp.down.Store(true) },
			fix:     func(r *rig) { r.issuerUp.down.Store(false) },
		},
		{
			name: "unreachable kube-apiserver", check: "kube-apiserver",
			breakIt: func(r *rig) { r.Kube.down.down.Store(true) },
			fix:     func(r *rig) { r.Kube.down.down.Store(false) },
		},
		{
			name: "unreachable kaddie-sessions", check: "kaddie-sessions",
			breakIt: func(r *rig) { r.Sessions.down.down.Store(true) },
			fix:     func(r *rig) { r.Sessions.down.down.Store(false) },
		},
		{
			name: "missing kaddie-sessions token volume", check: "sessions-token",
			opts: rigOpts{tokenAudience: str("")},
			fix:  func(r *rig) { r.WriteSessionsToken("kaddie-sessions", "") },
		},
		{
			name: "token bound to another audience", check: "sessions-token",
			opts: rigOpts{tokenAudience: str("https://kubernetes.default.svc")},
			fix:  func(r *rig) { r.WriteSessionsToken("kaddie-sessions", "") },
		},
		{
			name: "missing client ID", check: "oidc-client-id",
			opts: rigOpts{clientID: str("")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.opts)
			if tc.breakIt != nil {
				tc.breakIt(r)
			}
			for range 2 {
				if got := r.Ready(); got != http.StatusServiceUnavailable {
					t.Fatalf("/readyz = %d, want 503", got)
				}
			}
			line := r.failedCheck(tc.check)
			if line == nil {
				t.Fatalf("no log line names the check %q:\n%s", tc.check, r.Logs.String())
			}
			if line["problem"] == "" || line["fix"] == "" {
				t.Errorf("line %v lacks what is wrong or what to change", line)
			}
			if n := strings.Count(r.Logs.String(), `"check":"`+tc.check+`"`); n != 1 {
				t.Errorf("%d lines for the same unchanged failure across two probes, want 1", n)
			}
			if tc.fix == nil {
				return
			}
			tc.fix(r)
			if got := r.Ready(); got != http.StatusOK {
				t.Errorf("/readyz = %d after the fix, want 200", got)
			}
		})
	}
}

func TestUT31_ReadyOnlyWhenEveryCheckPasses(t *testing.T) {
	r := newRig(t, rigOpts{})
	if got := r.Ready(); got != http.StatusOK {
		t.Fatalf("/readyz = %d with every upstream up, want 200\n%s", got, r.Logs.String())
	}
	if !strings.Contains(r.Logs.String(), "startup checks passed") {
		t.Error("no line says the checks passed")
	}
}

func TestUT31_AnIssuerOutageAfterStartupRefusesSignInOnly(t *testing.T) {
	r := newRig(t, rigOpts{})
	idToken, refresh := r.Login("alice@example.com")
	r.Kube.register(idToken, alice)
	if got := r.Ready(); got != http.StatusOK {
		t.Fatalf("/readyz = %d before the outage", got)
	}
	if resp, body := r.Do("GET", "/api/whoami", "", "Authorization: Bearer "+idToken); resp.StatusCode != http.StatusOK {
		t.Fatalf("whoami before the outage = %d %s", resp.StatusCode, body)
	}

	r.issuerUp.down.Store(true)

	code, verifier, nonce, redirect := func() (string, string, string, string) {
		r.issuerUp.down.Store(false)
		defer r.issuerUp.down.Store(true)
		return r.authorize("alice@example.com")
	}()
	for name, call := range map[string]func() (*reply, string){
		"callback": func() (*reply, string) {
			return r.Do("POST", "/api/auth/callback", `{"code":"`+code+`","codeVerifier":"`+verifier+`","redirectURI":"`+redirect+`","nonce":"`+nonce+`"}`)
		},
		"refresh": func() (*reply, string) {
			return r.Do("POST", "/api/auth/refresh", `{"refreshToken":"`+refresh+`"}`)
		},
	} {
		resp, body := call()
		if resp.StatusCode != http.StatusServiceUnavailable || errCode(body) != "SignInUnavailable" {
			t.Errorf("%s with the issuer down = %d %s, want 503 SignInUnavailable", name, resp.StatusCode, body)
		}
	}
	if !strings.Contains(r.MetricsText(), `kaddie_ui_auth_total{outcome="SignInUnavailable"} 2`) {
		t.Error("SignInUnavailable is not counted twice")
	}

	if got := r.Ready(); got != http.StatusOK {
		t.Errorf("/readyz = %d after the outage, want 200: the pod keeps serving", got)
	}
	if resp, body := r.Do("GET", "/api/whoami", "", "Authorization: Bearer "+idToken); resp.StatusCode != http.StatusOK {
		t.Errorf("whoami during the outage = %d %s", resp.StatusCode, body)
	}
	if resp, body := r.Do("GET", "/api/k8s/api/v1/namespaces", "", "Authorization: Bearer "+idToken); resp.StatusCode != http.StatusOK {
		t.Errorf("kube proxy during the outage = %d %s", resp.StatusCode, body)
	}
	if resp, body := r.Do("GET", "/api/sessions", "", "Authorization: Bearer "+idToken); resp.StatusCode != http.StatusOK {
		t.Errorf("sessions proxy during the outage = %d %s", resp.StatusCode, body)
	}
	if resp, _ := r.Do("GET", "/api/config", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("/api/config during the outage = %d", resp.StatusCode)
	}

	r.issuerUp.down.Store(false)
	if resp, body := r.Do("POST", "/api/auth/refresh", `{"refreshToken":"`+refresh+`"}`); resp.StatusCode != http.StatusOK {
		t.Errorf("refresh after the issuer is back = %d %s", resp.StatusCode, body)
	}
}

func TestUT31_ASessionsRejectionIsShownAsAssertionRejectedWhileKubeRoutesWork(t *testing.T) {
	for name, setup := range map[string]func(*rig){
		"kaddie-sessions refuses the assertion": func(r *rig) { r.Sessions.reject.Store(true) },
		"the token has the wrong audience":      func(r *rig) { r.WriteSessionsToken("https://kubernetes.default.svc", "") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigOpts{})
			if got := r.Ready(); got != http.StatusOK {
				t.Fatalf("/readyz = %d", got)
			}
			r.Kube.register("viewer-token", alice)
			setup(r)

			resp, body := r.Do("GET", "/api/sessions", "", "Authorization: Bearer viewer-token")
			if resp.StatusCode != http.StatusBadGateway || errCode(body) != "AssertionRejected" || !strings.Contains(body, "wrong_audience") {
				t.Errorf("sessions request = %d %s, want 502 AssertionRejected with the reason", resp.StatusCode, body)
			}
			if !strings.Contains(r.MetricsText(), `kaddie_ui_auth_total{outcome="AssertionRejected"} 1`) {
				t.Error("kaddie_ui_auth_total{outcome=\"AssertionRejected\"} is not 1")
			}
			if resp.StatusCode == http.StatusUnauthorized {
				t.Error("a rejected assertion must not look like an expired token")
			}
			if resp, body := r.Do("GET", "/api/k8s/api/v1/namespaces", "", "Authorization: Bearer viewer-token"); resp.StatusCode != http.StatusOK {
				t.Errorf("kube route = %d %s, want 200", resp.StatusCode, body)
			}
		})
	}
}

func TestUT31_TheReadyzBodyNamesNothing(t *testing.T) {
	r := newRig(t, rigOpts{tokenAudience: str("")})
	resp, err := http.Get(r.Metrics.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if got := string(body); strings.Contains(got, r.TokenFile) || strings.Contains(got, "sessions-token") {
		t.Errorf("/readyz body %q names the failure; the log does", got)
	}
}
