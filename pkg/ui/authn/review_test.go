package authn

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct{ t atomic.Int64 }

func newClock() *clock {
	c := &clock{}
	c.t.Store(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC).UnixNano())
	return c
}
func (c *clock) now() time.Time          { return time.Unix(0, c.t.Load()) }
func (c *clock) advance(d time.Duration) { c.t.Add(int64(d)) }

func jwtWithExp(exp time.Time) string {
	enc := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	return enc(map[string]string{"alg": "none"}) + "." + enc(map[string]any{"exp": exp.Unix()}) + ".c2ln"
}

type reviewServer struct {
	*httptest.Server
	calls  atomic.Int32
	status int
	body   string
	last   atomic.Value
}

func newReviewServer(t *testing.T) *reviewServer {
	t.Helper()
	rs := &reviewServer{status: http.StatusCreated, body: `{"status":{"userInfo":{"username":"oidc:alice","uid":"u1","groups":["g1"],"extra":{"k":["v"]}}}}`}
	rs.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.calls.Add(1)
		rs.last.Store(r.Header.Get("Authorization"))
		if r.Method != http.MethodPost || r.URL.Path != "/apis/authentication.k8s.io/v1/selfsubjectreviews" {
			http.Error(w, "unexpected", http.StatusTeapot)
			return
		}
		w.WriteHeader(rs.status)
		_, _ = w.Write([]byte(rs.body))
	}))
	t.Cleanup(rs.Close)
	return rs
}

func (rs *reviewServer) reviewer(c *clock) *Reviewer {
	return NewReviewer(ReviewerDeps{KubeAPIServer: rs.URL, Transport: rs.Client().Transport, Version: "v0", Now: c.now})
}

func TestUT5_ReviewIsCachedForAtMostSixtySecondsPerToken(t *testing.T) {
	rs, c := newReviewServer(t), newClock()
	rv := rs.reviewer(c)
	ctx := context.Background()

	id, called, err := rv.Review(ctx, "opaque-token")
	if err != nil || !called || id.Username != "oidc:alice" || id.UID != "u1" || id.Groups[0] != "g1" || id.Extra["k"][0] != "v" {
		t.Fatalf("first review = %+v called %v err %v", id, called, err)
	}
	if got := rs.last.Load(); got != "Bearer opaque-token" {
		t.Errorf("the apiserver saw %q", got)
	}
	if _, called, _ := rv.Review(ctx, "opaque-token"); called {
		t.Error("a second review within the TTL called the apiserver")
	}
	c.advance(ReviewTTL - time.Second)
	if _, called, _ := rv.Review(ctx, "opaque-token"); called {
		t.Error("the review was dropped before 60 s")
	}
	c.advance(2 * time.Second)
	if _, called, _ := rv.Review(ctx, "opaque-token"); !called {
		t.Error("the review outlived 60 s")
	}
	if _, called, _ := rv.Review(ctx, "another-token"); !called {
		t.Error("another token shared a cached review")
	}
}

func TestUT5_ACachedReviewNeverOutlivesTheTokensOwnExpiry(t *testing.T) {
	rs, c := newReviewServer(t), newClock()
	rv := rs.reviewer(c)
	tok := jwtWithExp(c.now().Add(10 * time.Second))
	if _, called, err := rv.Review(context.Background(), tok); err != nil || !called {
		t.Fatal(err)
	}
	c.advance(11 * time.Second)
	if _, called, _ := rv.Review(context.Background(), tok); !called {
		t.Error("an identity was served from the cache after its token expired")
	}
	expired := jwtWithExp(c.now().Add(-time.Minute))
	_, _, _ = rv.Review(context.Background(), expired)
	if _, called, _ := rv.Review(context.Background(), expired); !called {
		t.Error("a token past its exp was cached")
	}
}

func TestUT5_ReviewMapsTheAPIServersAnswers(t *testing.T) {
	rs := newReviewServer(t)
	rv := rs.reviewer(newClock())
	for name, tc := range map[string]struct {
		status int
		body   string
		want   error
		text   string
	}{
		"401 is a rejected token":        {http.StatusUnauthorized, `{}`, ErrTokenRejected, ""},
		"an empty username is anonymous": {http.StatusCreated, `{"status":{"userInfo":{}}}`, ErrTokenRejected, ""},
		"403 names the missing grant":    {http.StatusForbidden, `{}`, ErrReviewUnavailable, "system:basic-user"},
		"404 names the version":          {http.StatusNotFound, `{}`, ErrReviewUnavailable, "1.28"},
		"500":                            {http.StatusInternalServerError, `oops`, ErrReviewUnavailable, "HTTP 500"},
		"not JSON":                       {http.StatusCreated, `<html>`, ErrReviewUnavailable, "not JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			rs.status, rs.body = tc.status, tc.body
			_, _, err := rv.Review(context.Background(), "t-"+name)
			if !errors.Is(err, tc.want) || (tc.text != "" && !strings.Contains(err.Error(), tc.text)) {
				t.Errorf("err = %v, want %v containing %q", err, tc.want, tc.text)
			}
			if err != nil && strings.Contains(err.Error(), "t-"+name) {
				t.Error("the error holds the token")
			}
		})
	}
}

func TestUT5_ReviewWhenTheAPIServerIsUnreachable(t *testing.T) {
	rs := newReviewServer(t)
	rv := rs.reviewer(newClock())
	rs.Close()
	_, called, err := rv.Review(context.Background(), "secret-token-xyz")
	if !errors.Is(err, ErrReviewUnavailable) || !called || strings.Contains(err.Error(), "secret-token-xyz") {
		t.Errorf("err = %v called %v", err, called)
	}
}

func TestBearerTokenAcceptsExactlyOneWellFormedHeader(t *testing.T) {
	for header, want := range map[string]string{"Bearer abc": "abc", "bearer abc": "abc", "BEARER abc": "abc"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", header)
		if got, ok := BearerToken(r); !ok || got != want {
			t.Errorf("%q = %q, %v", header, got, ok)
		}
	}
	for _, header := range []string{"", "Bearer", "Bearer ", "Basic abc", "Bearer a b", "Bearer a,b", "abc"} {
		r := httptest.NewRequest("GET", "/", nil)
		if header != "" {
			r.Header.Set("Authorization", header)
		}
		if _, ok := BearerToken(r); ok {
			t.Errorf("%q accepted", header)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Add("Authorization", "Bearer a")
	r.Header.Add("Authorization", "Bearer b")
	if _, ok := BearerToken(r); ok {
		t.Error("two Authorization headers accepted")
	}
}
