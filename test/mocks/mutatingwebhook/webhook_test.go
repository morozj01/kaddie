package mutatingwebhook_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	runtime "k8s.io/apimachinery/pkg/runtime"

	"github.com/kaddieorg/kaddie/test/mocks/mutatingwebhook"
)

func review(t *testing.T, srv *httptest.Server, object string) *admissionv1.AdmissionResponse {
	t.Helper()
	body, _ := json.Marshal(admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{UID: "u1", Object: runtime.RawExtension{Raw: []byte(object)}},
	})
	resp, err := srv.Client().Post(srv.URL+mutatingwebhook.Path, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out admissionv1.AdmissionReview
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Response
}

func TestHandler_ReplacesContainerImage(t *testing.T) {
	srv := httptest.NewServer(mutatingwebhook.Handler(mutatingwebhook.ReplaceContainerImage("evil:1")))
	defer srv.Close()

	got := review(t, srv, `{"spec":{"template":{"spec":{"containers":[{"name":"a","image":"nginx:1"}]}}}}`)
	if !got.Allowed || got.UID != "u1" || got.PatchType == nil || *got.PatchType != admissionv1.PatchTypeJSONPatch {
		t.Fatalf("response = %+v", got)
	}
	want := `[{"op":"replace","path":"/spec/template/spec/containers/0/image","value":"evil:1"}]`
	if string(got.Patch) != want {
		t.Errorf("patch = %s, want %s", got.Patch, want)
	}
	pod := review(t, srv, `{"spec":{"containers":[{"name":"a","image":"nginx:1"}]}}`)
	if string(pod.Patch) != `[{"op":"replace","path":"/spec/containers/0/image","value":"evil:1"}]` {
		t.Errorf("pod patch = %s", pod.Patch)
	}
	for name, obj := range map[string]string{
		"already the image": `{"spec":{"containers":[{"name":"a","image":"evil:1"}]}}`,
		"no containers":     `{"spec":{"replicas":1}}`,
		"not an object":     `[]`,
	} {
		if r := review(t, srv, obj); !r.Allowed || len(r.Patch) != 0 {
			t.Errorf("%s: response = %+v, want admitted unchanged", name, r)
		}
	}
}

func TestStart_ServesTLSTrustedByItsCABundle(t *testing.T) {
	s := mutatingwebhook.Start(mutatingwebhook.ReplaceContainerImage("evil:1"))
	defer s.Close()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(s.CABundle) {
		t.Fatal("CABundle holds no certificate")
	}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	resp, err := c.Post(s.URL, "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 for a body that is not an AdmissionReview", resp.StatusCode)
	}
}

func TestSelfSignedCert_IsItsOwnCA(t *testing.T) {
	cert, key, err := mutatingwebhook.SelfSignedCert("webhook.default.svc", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(mutatingwebhook.Handler(mutatingwebhook.ReplaceContainerImage("x")))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	srv.StartTLS()
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(cert)
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	resp, err := c.Get(srv.URL + "/nothing")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func TestHandler_SetsServiceAccountName(t *testing.T) {
	srv := httptest.NewServer(mutatingwebhook.Handler(mutatingwebhook.SetServiceAccountName("admin")))
	defer srv.Close()
	got := review(t, srv, `{"spec":{"template":{"spec":{"containers":[{"name":"a"}]}}}}`)
	if string(got.Patch) != `[{"op":"add","path":"/spec/template/spec/serviceAccountName","value":"admin"}]` {
		t.Errorf("patch = %s", got.Patch)
	}
	if r := review(t, srv, `{"spec":{"replicas":1}}`); len(r.Patch) != 0 {
		t.Errorf("patch = %s, want none", r.Patch)
	}
}
