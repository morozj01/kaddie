package main

import (
	"crypto/tls"
	"net/http"
	"testing"
	"time"
)

// The API server holds connections for agents it doesn't control: a client
// that stalls mid-body or goes quiet between requests must not hold one open,
// and a slow tool call must not be cut off by the server.
func TestAPIServerTimeouts(t *testing.T) {
	srv := newAPIServer(":0", http.NotFoundHandler(), &tls.Config{MinVersion: tls.VersionTLS12})
	if srv.ReadHeaderTimeout <= 0 {
		t.Error("ReadHeaderTimeout is unset")
	}
	if srv.ReadTimeout <= 0 || srv.ReadTimeout > time.Minute {
		t.Errorf("ReadTimeout = %v, want bounded and at most a minute", srv.ReadTimeout)
	}
	if srv.IdleTimeout <= 0 || srv.IdleTimeout > 5*time.Minute {
		t.Errorf("IdleTimeout = %v, want set and at most five minutes", srv.IdleTimeout)
	}
	if srv.WriteTimeout != 0 && srv.WriteTimeout < 30*time.Second {
		t.Errorf("WriteTimeout = %v would cut off a slow tool call", srv.WriteTimeout)
	}
}
