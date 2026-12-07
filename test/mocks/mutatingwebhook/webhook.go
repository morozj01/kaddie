// Package mutatingwebhook is a tiny mutating admission webhook for tests
// (base T40, UI spec UT11). It changes a protected field, such as a
// container image, on the objects it is told to, so a dry run shows the
// change an admission webhook made on top of a request's own. It is never
// shipped.
//
// Handler serves the admission.k8s.io/v1 AdmissionReview protocol and works
// behind any TLS server: envtest's (Start and Configuration), or one in a kind
// cluster (SelfSignedCert makes its certificate).
package mutatingwebhook

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Path is where the webhook listens.
const Path = "/mutate"

// PatchOp is one RFC 6902 operation of the response.
type PatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value,omitempty"`
}

// Mutator returns the operations to apply to the object of an admission
// request, or none to admit it unchanged.
type Mutator func(req *admissionv1.AdmissionRequest) []PatchOp

// Handler serves AdmissionReviews, admitting every object and applying what
// mutate returns.
func Handler(mutate Mutator) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+Path, func(w http.ResponseWriter, r *http.Request) {
		var review admissionv1.AdmissionReview
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&review); err != nil || review.Request == nil {
			http.Error(w, "not an AdmissionReview", http.StatusBadRequest)
			return
		}
		resp := &admissionv1.AdmissionResponse{UID: review.Request.UID, Allowed: true}
		if ops := mutate(review.Request); len(ops) > 0 {
			patch, err := json.Marshal(ops)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			pt := admissionv1.PatchTypeJSONPatch
			resp.Patch, resp.PatchType = patch, &pt
		}
		review.Response, review.Request = resp, nil
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	})
	return mux
}

// ReplaceContainerImage returns a Mutator that sets the image of the first
// container of every Pod and pod-template object it sees (Deployment,
// StatefulSet, DaemonSet, Job) to image. An object already running image, or
// without containers, is admitted unchanged.
func ReplaceContainerImage(image string) Mutator {
	return func(req *admissionv1.AdmissionRequest) []PatchOp {
		var obj struct {
			Spec struct {
				Containers []struct {
					Image string `json:"image"`
				} `json:"containers"`
				Template struct {
					Spec struct {
						Containers []struct {
							Image string `json:"image"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		}
		if json.Unmarshal(req.Object.Raw, &obj) != nil {
			return nil
		}
		switch {
		case len(obj.Spec.Containers) > 0 && obj.Spec.Containers[0].Image != image:
			return []PatchOp{{Op: "replace", Path: "/spec/containers/0/image", Value: image}}
		case len(obj.Spec.Template.Spec.Containers) > 0 && obj.Spec.Template.Spec.Containers[0].Image != image:
			return []PatchOp{{Op: "replace", Path: "/spec/template/spec/containers/0/image", Value: image}}
		}
		return nil
	}
}

// Server is a running webhook over TLS.
type Server struct {
	// URL is the webhook's endpoint, https://127.0.0.1:<port>/mutate.
	URL string
	// CABundle is the PEM certificate the API server must trust.
	CABundle []byte

	srv *httptest.Server
}

// Start serves Handler(mutate) over TLS on the loopback interface, for an
// API server on the same machine such as envtest's.
func Start(mutate Mutator) *Server {
	srv := httptest.NewTLSServer(Handler(mutate))
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	return &Server{URL: srv.URL + Path, CABundle: ca, srv: srv}
}

// Close stops the server.
func (s *Server) Close() { s.srv.Close() }

// Configuration is a MutatingWebhookConfiguration sending the objects of
// rules, and only those that match objectSelector when it isn't nil, to the
// server. A webhook outage lets requests through (failurePolicy Ignore), so
// a stopped test can't wedge the cluster.
func (s *Server) Configuration(name string, rules []admissionregistrationv1.RuleWithOperations, objectSelector *metav1.LabelSelector) *admissionregistrationv1.MutatingWebhookConfiguration {
	url := s.URL
	none := admissionregistrationv1.SideEffectClassNone
	ignore := admissionregistrationv1.Ignore
	return &admissionregistrationv1.MutatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Webhooks: []admissionregistrationv1.MutatingWebhook{{
			Name:                    name + ".mock.kaddie.test",
			ClientConfig:            admissionregistrationv1.WebhookClientConfig{URL: &url, CABundle: s.CABundle},
			Rules:                   rules,
			ObjectSelector:          objectSelector,
			SideEffects:             &none,
			FailurePolicy:           &ignore,
			AdmissionReviewVersions: []string{"v1"},
		}},
	}
}

// SelfSignedCert returns a PEM certificate and key for hosts (DNS names and
// IPs), valid for a day, that is its own CA: the certificate is also the
// CABundle. For serving Handler in a cluster.
func SelfSignedCert(hosts ...string) (certPEM, keyPEM []byte, err error) {
	if len(hosts) == 0 {
		return nil, nil, errors.New("mutatingwebhook: no hosts")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 126))
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: hosts[0]},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}

// SetServiceAccountName returns a Mutator that sets serviceAccountName on
// every Pod and pod-template object it sees (Deployment, StatefulSet,
// DaemonSet, Job).
func SetServiceAccountName(name string) Mutator {
	return func(req *admissionv1.AdmissionRequest) []PatchOp {
		var obj struct {
			Spec struct {
				Containers []json.RawMessage `json:"containers"`
				Template   *struct {
					Spec struct {
						Containers []json.RawMessage `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		}
		if json.Unmarshal(req.Object.Raw, &obj) != nil {
			return nil
		}
		switch {
		case len(obj.Spec.Containers) > 0:
			return []PatchOp{{Op: "add", Path: "/spec/serviceAccountName", Value: name}}
		case obj.Spec.Template != nil && len(obj.Spec.Template.Spec.Containers) > 0:
			return []PatchOp{{Op: "add", Path: "/spec/template/spec/serviceAccountName", Value: name}}
		}
		return nil
	}
}
