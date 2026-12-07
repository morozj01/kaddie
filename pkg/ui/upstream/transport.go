// Package upstream holds what kaddie-ui's three egress paths share: an HTTP
// transport that trusts a CA bundle read from a mounted file and follows its
// renewal, a reader for the projected ServiceAccount token that follows the
// kubelet's rotation, and a latency-recording wrapper.
package upstream

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Transport is an http.RoundTripper that verifies servers against the PEM
// bundle in a file and rebuilds itself when the file changes, so a renewed
// kaddie-ca (or kube-root-ca.crt) takes effect without a restart. It never
// consults environment proxies.
type Transport struct {
	caFile      string
	systemRoots bool

	mu   sync.Mutex
	mod  time.Time
	size int64
	rt   *http.Transport
}

// Options tune NewTransport.
type Options struct {
	// SystemRoots also trusts the host's root CAs. With an empty caFile that
	// is the only trust there is.
	SystemRoots bool
}

// NewTransport returns a transport trusting caFile (and, per opts, the system
// roots). The file is read on first use and again whenever it changes, so a
// missing file fails the request, not construction.
func NewTransport(caFile string, opts Options) *Transport {
	return &Transport{caFile: caFile, systemRoots: opts.SystemRoots}
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	rt, err := t.current()
	if err != nil {
		return nil, err
	}
	return rt.RoundTrip(r)
}

// CloseIdleConnections implements the optional interface http.Client uses.
func (t *Transport) CloseIdleConnections() {
	t.mu.Lock()
	rt := t.rt
	t.mu.Unlock()
	if rt != nil {
		rt.CloseIdleConnections()
	}
}

func (t *Transport) current() (*http.Transport, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var mod time.Time
	var size int64
	if t.caFile != "" {
		fi, err := os.Stat(t.caFile)
		if err != nil {
			return nil, fmt.Errorf("CA bundle %s: %w", t.caFile, err)
		}
		mod, size = fi.ModTime(), fi.Size()
	}
	if t.rt != nil && mod.Equal(t.mod) && size == t.size {
		return t.rt, nil
	}
	pool, err := t.pool()
	if err != nil {
		return nil, err
	}
	next := &http.Transport{
		TLSClientConfig:       &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	if t.rt != nil {
		t.rt.CloseIdleConnections()
	}
	t.rt, t.mod, t.size = next, mod, size
	return next, nil
}

func (t *Transport) pool() (*x509.CertPool, error) {
	var pool *x509.CertPool
	if t.systemRoots {
		var err error
		if pool, err = x509.SystemCertPool(); err != nil {
			pool = x509.NewCertPool()
		}
	} else {
		pool = x509.NewCertPool()
	}
	if t.caFile == "" {
		return pool, nil
	}
	pem, err := os.ReadFile(t.caFile)
	if err != nil {
		return nil, fmt.Errorf("CA bundle %s: %w", t.caFile, err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("CA bundle %s holds no PEM certificate", t.caFile)
	}
	return pool, nil
}

type timed struct {
	next http.RoundTripper
	hist prometheus.Observer
}

// Timed records the time to response headers of every round trip in hist.
func Timed(next http.RoundTripper, hist prometheus.Observer) http.RoundTripper {
	return timed{next: next, hist: hist}
}

func (t timed) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.next.RoundTrip(r)
	t.hist.Observe(time.Since(start).Seconds())
	return resp, err
}

// FailureCause is why a request failed, without the method and URL a
// *url.Error wraps around it.
func FailureCause(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}
