package startup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

// Names of the checks, as logged.
const (
	CheckIssuer       = "oidc-issuer"
	CheckClientID     = "oidc-client-id"
	CheckClientSecret = "oidc-client-secret" //nolint:gosec // G101: the name of a check, not a credential.
	CheckKubeAPI      = "kube-apiserver"
	CheckSessions     = "kaddie-sessions"
	CheckSessionToken = "sessions-token"
)

// SessionsAudience is the audience the projected token must be bound to.
const SessionsAudience = "kaddie-sessions"

// Deps are what the table of ui §4.5 checks.
type Deps struct {
	// Issuer loads discovery and the JWKS (pkg/ui/authn.Issuer.Load).
	Issuer    func(ctx context.Context) error
	IssuerURL string

	ClientID string
	// SecretFile and SecretName: set when the client is confidential.
	SecretFile string
	SecretName string

	KubeAPIServer string
	KubeTransport http.RoundTripper

	SessionsURL       string
	SessionsTransport http.RoundTripper
	// Token is kaddie-ui's projected kaddie-sessions token.
	Token *upstream.TokenFile
}

// Checks returns the table of ui §4.5.
func Checks(d Deps) []Check {
	checks := []Check{
		{
			Name: CheckIssuer,
			Fix:  "set ui.oidc.issuer to the issuer URL the kube-apiserver trusts, and make it reachable from the kaddie-ui pod (discovery, JWKS); for a private CA set ui.oidc.caSecretName",
			Run: func(ctx context.Context) error {
				if err := d.Issuer(ctx); err != nil {
					return fmt.Errorf("issuer %s: %w", d.IssuerURL, err)
				}
				return nil
			},
		},
		{
			Name: CheckClientID,
			Fix:  "set ui.oidc.clientID to the OIDC client ID registered for kaddie-ui",
			Run: func(context.Context) error {
				if strings.TrimSpace(d.ClientID) == "" {
					return errors.New("oidc.clientID is empty")
				}
				return nil
			},
		},
		{
			Name: CheckKubeAPI,
			Fix:  "make the kube-apiserver reachable from the kaddie-ui pod and trusted through the kube-root-ca.crt mount (--kube-apiserver, --kube-ca-file)",
			Run: func(ctx context.Context) error {
				return answers(ctx, d.KubeTransport, d.KubeAPIServer+"/version", "kube-apiserver")
			},
		},
		{
			Name: CheckSessions,
			Fix:  "make kaddie-sessions reachable at sessionsURL and its serving certificate (kaddie-sessions-tls) chain to the ca.crt of the kaddie-ca Secret and name its Service",
			Run: func(ctx context.Context) error {
				return answers(ctx, d.SessionsTransport, strings.TrimRight(d.SessionsURL, "/")+"/", "kaddie-sessions")
			},
		},
		{
			Name: CheckSessionToken,
			Fix:  "project a serviceAccountToken with audience kaddie-sessions into the kaddie-ui pod at the configured sessionsTokenFile (the chart's sessions-token volume), under the kaddie-ui ServiceAccount",
			Run: func(context.Context) error {
				tok, err := d.Token.Token()
				if err != nil {
					return err
				}
				claims, err := upstream.UnverifiedClaims(tok)
				if err != nil {
					return fmt.Errorf("token file %s: %w", d.Token.Path(), err)
				}
				if !slices.Contains(claims.Audience, SessionsAudience) {
					return fmt.Errorf("token file %s is bound to audience %q, not %q", d.Token.Path(), strings.Join(claims.Audience, ","), SessionsAudience)
				}
				return nil
			},
		},
	}
	if d.SecretFile != "" {
		checks = append(checks, Check{
			Name: CheckClientSecret,
			Fix:  fmt.Sprintf("create the Secret %s (ui.oidc.clientSecretName) in kaddie-system with the key clientSecret: kubectl -n kaddie-system create secret generic %s --from-literal=clientSecret=<client secret>", d.SecretName, d.SecretName),
			Run: func(context.Context) error {
				b, err := os.ReadFile(d.SecretFile)
				if err != nil {
					return fmt.Errorf("the OIDC client secret file %s is missing: the Secret %s (ui.oidc.clientSecretName) or its key clientSecret does not exist", d.SecretFile, d.SecretName)
				}
				if strings.TrimSpace(string(b)) == "" {
					return fmt.Errorf("the OIDC client secret file %s is empty: the key clientSecret of the Secret %s has no value", d.SecretFile, d.SecretName)
				}
				return nil
			},
		})
	}
	return checks
}

func answers(ctx context.Context, rt http.RoundTripper, target, what string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("%s address %q: %w", what, target, err)
	}
	resp, err := (&http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s did not answer at %s: %w", what, target, err)
	}
	_ = resp.Body.Close()
	return nil
}
