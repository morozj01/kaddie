// Command capture is a recording reverse proxy for the kaddie-ui e2e tests
// (ui UT2, UT5: "network capture"). The test points kaddie-ui's sessionsURL at
// it; it forwards every request to the real kaddie-sessions over TLS and
// records what arrived: method, path and headers (a test-only mock, so tokens
// are recorded to let the test compare them). It is never shipped.
//
// The proxy listens with TLS (the certificate is signed by the stack's CA,
// which kaddie-ui already trusts as kaddie-ca) and serves a plain HTTP admin
// API on -admin: GET /admin/requests, DELETE /admin/requests.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"sync"
	"time"
)

type record struct {
	Method string      `json:"method"`
	Path   string      `json:"path"`
	Query  string      `json:"query"`
	Header http.Header `json:"header"`
}

func main() {
	listen := flag.String("listen", ":8443", "TLS listen address")
	admin := flag.String("admin", ":8081", "plain HTTP admin address")
	cert := flag.String("tls-cert", "/tls/tls.crt", "TLS certificate")
	key := flag.String("tls-key", "/tls/tls.key", "TLS key")
	upstream := flag.String("upstream", "", "the real kaddie-sessions URL")
	caFile := flag.String("ca", "/ca/ca.crt", "CA that signed the upstream")
	serverName := flag.String("upstream-server-name", "", "name the upstream's certificate carries, when it is not the host of -upstream")
	flag.Parse()

	target, err := url.Parse(*upstream)
	if err != nil || target.Host == "" {
		log.Fatalf("-upstream %q: not an absolute URL", *upstream)
	}
	pem, err := os.ReadFile(*caFile)
	if err != nil {
		log.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)

	var mu sync.Mutex
	var seen []record
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: *serverName}}
	front := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, record{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Header: r.Header.Clone()})
		mu.Unlock()
		proxy.ServeHTTP(w, r)
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/requests", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(seen)
	})
	mux.HandleFunc("DELETE /admin/requests", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		seen = nil
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	go func() {
		log.Fatal((&http.Server{Addr: *admin, Handler: mux, ReadHeaderTimeout: 5 * time.Second}).ListenAndServe())
	}()
	log.Printf("capture proxy on %s for %s", *listen, *upstream)
	log.Fatal((&http.Server{Addr: *listen, Handler: front, ReadHeaderTimeout: 5 * time.Second}).ListenAndServeTLS(*cert, *key))
}
