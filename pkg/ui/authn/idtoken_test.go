package authn

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

type testIssuer struct {
	*httptest.Server
	t     *testing.T
	keys  atomic.Pointer[[]jose.JSONWebKey]
	fetch atomic.Int32
	down  atomic.Bool
}

func newTestIssuer(t *testing.T) *testIssuer {
	t.Helper()
	ti := &testIssuer{t: t}
	ti.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ti.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": ti.URL, "jwks_uri": ti.URL + "/keys",
				"authorization_endpoint": ti.URL + "/authorize", "token_endpoint": ti.URL + "/token",
				"id_token_signing_alg_values_supported": []string{"RS256"},
			})
		case "/keys":
			ti.fetch.Add(1)
			ks := jose.JSONWebKeySet{}
			for _, k := range *ti.keys.Load() {
				ks.Keys = append(ks.Keys, k.Public())
			}
			_ = json.NewEncoder(w).Encode(ks)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ti.Close)
	return ti
}

type signingKey struct {
	key *rsa.PrivateKey
	jwk jose.JSONWebKey
}

func newSigningKey(t *testing.T, kid string) signingKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return signingKey{key: k, jwk: jose.JSONWebKey{Key: k, KeyID: kid, Algorithm: "RS256", Use: "sig"}}
}

func (s signingKey) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: s.jwk}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	obj, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := obj.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (ti *testIssuer) setKeys(keys ...signingKey) {
	var jwks []jose.JSONWebKey
	for _, k := range keys {
		jwks = append(jwks, k.jwk)
	}
	ti.keys.Store(&jwks)
}

func (ti *testIssuer) issuer(c *clock) *Issuer {
	ti.t.Helper()
	ca := filepath.Join(ti.t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ti.Certificate().Raw}), 0o600); err != nil {
		ti.t.Fatal(err)
	}
	return NewIssuer(IssuerConfig{URL: ti.URL, ClientID: "kaddie-ui", CAFile: ca, Now: c.now})
}

func (ti *testIssuer) claims(c *clock, over map[string]any) map[string]any {
	m := map[string]any{
		"iss": ti.URL, "sub": "alice", "aud": "kaddie-ui", "nonce": "n1",
		"iat": c.now().Unix(), "exp": c.now().Add(time.Hour).Unix(),
	}
	for k, v := range over {
		m[k] = v
	}
	return m
}

func withIDToken(raw string) *oauth2.Token {
	return (&oauth2.Token{AccessToken: "a"}).WithExtra(map[string]any{"id_token": raw})
}

func TestOIDC_IDTokenIsVerifiedForSignatureIssuerAudienceExpiryAndNonce(t *testing.T) {
	ti, c := newTestIssuer(t), newClock()
	good, other := newSigningKey(t, "k1"), newSigningKey(t, "k1")
	ti.setKeys(good)
	iss := ti.issuer(c)
	st, err := iss.state(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		token string
		nonce string
		fail  string
	}{
		{"valid", good.sign(t, ti.claims(c, nil)), "n1", ""},
		{"audience list including the client", good.sign(t, ti.claims(c, map[string]any{"aud": []string{"other", "kaddie-ui"}})), "n1", ""},
		{"signed by another key", other.sign(t, ti.claims(c, nil)), "n1", "signature"},
		{"another issuer", good.sign(t, ti.claims(c, map[string]any{"iss": "https://evil.example.com"})), "n1", "issuer"},
		{"another audience", good.sign(t, ti.claims(c, map[string]any{"aud": "someone-else"})), "n1", "audience"},
		{"expired", good.sign(t, ti.claims(c, map[string]any{"exp": c.now().Add(-time.Minute).Unix()})), "n1", "expired"},
		{"another nonce", good.sign(t, ti.claims(c, nil)), "n2", "nonce"},
		{"no nonce claim", good.sign(t, ti.claims(c, map[string]any{"nonce": ""})), "n1", "nonce"},
		{"not a JWT", "abc.def", "n1", "malformed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok, err := iss.verified(context.Background(), st, withIDToken(tc.token), tc.nonce, true)
			if tc.fail == "" {
				if err != nil || tok.IDToken != tc.token {
					t.Fatalf("err = %v", err)
				}
				return
			}
			var ie *ErrIDToken
			if !errors.As(err, &ie) || !strings.Contains(ie.Reason, tc.fail) {
				t.Fatalf("err = %v, want an ID token refusal naming %q", err, tc.fail)
			}
			if strings.Contains(err.Error(), tc.token) {
				t.Error("the refusal holds the token")
			}
		})
	}

	if _, err := iss.verified(context.Background(), st, &oauth2.Token{AccessToken: "a"}, "n1", true); err == nil {
		t.Error("a token response without an id_token verified")
	}
	if _, err := iss.verified(context.Background(), st, withIDToken(good.sign(t, ti.claims(c, map[string]any{"nonce": ""}))), "", false); err != nil {
		t.Errorf("refresh result without a nonce: %v", err)
	}
}

func TestOIDC_JWKSRefreshesOnAnUnknownKeyIDAtMostEveryFiveMinutes(t *testing.T) {
	ti, c := newTestIssuer(t), newClock()
	k1, k2 := newSigningKey(t, "k1"), newSigningKey(t, "k2")
	ti.setKeys(k1)
	iss := ti.issuer(c)
	st, err := iss.state(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	verify := func(tok string) error {
		_, err := iss.verified(context.Background(), st, withIDToken(tok), "n1", true)
		return err
	}
	if ti.fetch.Load() != 1 {
		t.Fatalf("%d fetches at load, want 1", ti.fetch.Load())
	}

	forged := newSigningKey(t, "k1")
	for range 20 {
		_ = verify(forged.sign(t, ti.claims(c, nil)))
		if err := verify(k1.sign(t, ti.claims(c, nil))); err != nil {
			t.Fatal(err)
		}
	}
	if ti.fetch.Load() != 1 {
		t.Errorf("%d fetches after tokens under a known kid, want 1", ti.fetch.Load())
	}

	ti.setKeys(k1, k2)
	c.advance(time.Minute)
	for range 50 {
		if err := verify(k2.sign(t, ti.claims(c, nil))); err == nil {
			t.Fatal("a token under a key kaddie-ui has not fetched yet verified inside the refresh interval")
		}
	}
	if ti.fetch.Load() != 1 {
		t.Errorf("%d fetches inside the interval, want 1", ti.fetch.Load())
	}
	c.advance(KeyRefreshInterval)
	if err := verify(k2.sign(t, ti.claims(c, nil))); err != nil {
		t.Fatalf("after the interval the rotated key must verify: %v", err)
	}
	if ti.fetch.Load() != 2 {
		t.Errorf("%d fetches after the interval, want 2", ti.fetch.Load())
	}
	c.advance(KeyRefreshInterval + time.Second)
	for i := range 30 {
		bogus := newSigningKey(t, "bogus-"+string(rune('a'+i%26)))
		_ = verify(bogus.sign(t, ti.claims(c, nil)))
	}
	if ti.fetch.Load() != 3 {
		t.Errorf("%d fetches for a flood of unknown key IDs, want 3 in all", ti.fetch.Load())
	}
}

func TestOIDC_LoadFailsClearlyWhenDiscoveryOrKeysAreBad(t *testing.T) {
	ti, c := newTestIssuer(t), newClock()
	ti.setKeys(newSigningKey(t, "k1"))
	iss := ti.issuer(c)
	ti.down.Store(true)
	if err := iss.Load(context.Background()); err == nil || !strings.Contains(err.Error(), "discovery") {
		t.Errorf("issuer down: err = %v, want one naming discovery", err)
	}
	ti.down.Store(false)
	empty := []jose.JSONWebKey{}
	ti.keys.Store(&empty)
	if err := iss.Load(context.Background()); err == nil || !strings.Contains(err.Error(), "JWKS") {
		t.Errorf("no keys: err = %v, want one naming the JWKS", err)
	}
	ti.setKeys(newSigningKey(t, "k1"))
	if err := iss.Load(context.Background()); err != nil {
		t.Errorf("recovered issuer: %v", err)
	}
	ti.down.Store(true)
	if err := iss.Load(context.Background()); err != nil {
		t.Errorf("a loaded issuer failed Load during an outage: %v", err)
	}
	if auth, _ := iss.Endpoints(); auth != ti.URL+"/authorize" {
		t.Errorf("authorization endpoint = %q", auth)
	}
}
