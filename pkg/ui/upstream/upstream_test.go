package upstream

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func selfSigned(t *testing.T, cn string) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func serverWith(t *testing.T, cert tls.Certificate) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func get(rt http.RoundTripper, url string) error {
	req, _ := http.NewRequest("GET", url, nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func TestTransportFollowsARenewedCABundle(t *testing.T) {
	certA, pemA := selfSigned(t, "ca-a")
	certB, pemB := selfSigned(t, "ca-b")
	a, b := serverWith(t, certA), serverWith(t, certB)
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, pemA, 0o600); err != nil {
		t.Fatal(err)
	}
	rt := NewTransport(ca, Options{})

	if err := get(rt, a.URL); err != nil {
		t.Fatalf("a server signed by the bundle's CA: %v", err)
	}
	if err := get(rt, b.URL); err == nil {
		t.Fatal("a server signed by another CA was trusted")
	}
	if err := os.WriteFile(ca, append(pemB, pemA...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := get(rt, b.URL); err != nil {
		t.Errorf("after the bundle changed: %v", err)
	}
	if err := get(rt, a.URL); err != nil {
		t.Errorf("the old CA, still in the bundle: %v", err)
	}
}

func TestTransportErrorsNameTheBundle(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.crt")
	if err := get(NewTransport(missing, Options{}), "https://127.0.0.1:1"); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("missing bundle: %v", err)
	}
	junk := filepath.Join(t.TempDir(), "junk.crt")
	if err := os.WriteFile(junk, []byte("not pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := get(NewTransport(junk, Options{}), "https://127.0.0.1:1"); err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Errorf("junk bundle: %v", err)
	}
}

func TestTokenFileFollowsTheKubeletsRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	f := NewTokenFile(path)
	if _, err := f.Token(); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("missing file: %v", err)
	}
	if err := os.WriteFile(path, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Token(); err != nil || got != "one" {
		t.Fatalf("= %q, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("two-longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Token(); err != nil || got != "two-longer" {
		t.Errorf("after rotation = %q, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Token(); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty file: %v", err)
	}
}

func TestUnverifiedClaimsReadsAudienceAsStringOrList(t *testing.T) {
	enc := func(s string) string {
		return "e30." + b64(s) + ".c2ln"
	}
	for payload, want := range map[string]string{
		`{"aud":"kaddie-sessions"}`:           "kaddie-sessions",
		`{"aud":["x","kaddie-sessions"]}`:     "x,kaddie-sessions",
		`{"aud":["kaddie-sessions"],"exp":5}`: "kaddie-sessions",
	} {
		c, err := UnverifiedClaims(enc(payload))
		if err != nil || strings.Join(c.Audience, ",") != want {
			t.Errorf("%s = %v, %v", payload, c, err)
		}
	}
	if c, _ := UnverifiedClaims(enc(`{"exp":5}`)); !c.HasExp || c.Expiry.Unix() != 5 {
		t.Errorf("exp = %+v", c)
	}
	for _, bad := range []string{"", "a.b", "a.!!!.c", enc(`not json`), enc(`{"aud":5}`)} {
		if _, err := UnverifiedClaims(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
