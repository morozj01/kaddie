package authn

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: t0} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// jwtExp builds a JWT-shaped token whose payload carries exp; name makes the
// token distinct.
func jwtExp(name string, exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	payload, _ := json.Marshal(map[string]any{"exp": exp.Unix(), "sub": name})
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc(payload) + "." + enc([]byte("sig-"+name))
}

func status(username string) TokenStatus {
	return TokenStatus{Authenticated: true, Username: username, Audiences: []string{Audience}}
}

func request(t *testing.T, path string, headers ...string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	for i := 0; i < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	return r
}

func bearer(token string) string { return "Bearer " + token }

func assertionFor(t *testing.T, id Identity) string {
	t.Helper()
	a, err := EncodeAssertion(id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// logSink captures slog output so tests can assert on audit events.
type logSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *logSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *logSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *logSink) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(s, nil))
}

func wantCount(t *testing.T, m *Metrics, method, outcome string, want int) {
	t.Helper()
	if got := int(testutil.ToFloat64(m.Auth.WithLabelValues(method, outcome))); got != want {
		t.Errorf("auth_total{%s,%s} = %d, want %d", method, outcome, got, want)
	}
}
