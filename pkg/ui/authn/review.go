package authn

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	kauthn "github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

// ReviewTTL is the longest an identity review is cached (ui §3.5, §8.4).
const ReviewTTL = 60 * time.Second

const (
	reviewTimeout = 10 * time.Second
	maxReviewBody = 1 << 20
	maxCached     = 10000
)

// Errors of Review. Both carry no token.
var (
	// ErrTokenRejected means the kube-apiserver does not accept the token:
	// expired, revoked or never valid. The caller answers 401.
	ErrTokenRejected = errors.New("the kube-apiserver does not accept the token")
	// ErrReviewUnavailable means the review could not be made.
	ErrReviewUnavailable = errors.New("the identity review could not be made")
)

// ReviewerDeps configures NewReviewer.
type ReviewerDeps struct {
	KubeAPIServer string
	// Transport reaches the kube-apiserver, verified against kube-root-ca.crt.
	Transport http.RoundTripper
	Metrics   *server.Metrics
	Version   string
	Now       func() time.Time
}

// Reviewer asks the kube-apiserver who a kube token belongs to
// (SelfSubjectReview), as the viewer, and caches the answer for at most
// ReviewTTL keyed by the token's SHA-256. The cache holds the identity only,
// never the token.
type Reviewer struct {
	d      ReviewerDeps
	client *http.Client
	url    string
	now    func() time.Time

	mu    sync.Mutex
	cache map[[32]byte]cached
}

type cached struct {
	id      kauthn.Identity
	expires time.Time
}

func NewReviewer(d ReviewerDeps) *Reviewer {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	rt := d.Transport
	if d.Metrics != nil {
		rt = upstream.Timed(rt, d.Metrics.UpstreamLatency.WithLabelValues("kube"))
	}
	return &Reviewer{
		d:      d,
		client: &http.Client{Transport: rt, CheckRedirect: noRedirect},
		url:    strings.TrimRight(d.KubeAPIServer, "/") + "/apis/authentication.k8s.io/v1/selfsubjectreviews",
		now:    now,
		cache:  map[[32]byte]cached{},
	}
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Review returns the identity the kube-apiserver reports for token. called
// tells a caller whether the apiserver was called.
func (rv *Reviewer) Review(ctx context.Context, token string) (id kauthn.Identity, called bool, err error) {
	key := sha256.Sum256([]byte(token))
	now := rv.now()
	rv.mu.Lock()
	if c, ok := rv.cache[key]; ok && now.Before(c.expires) {
		rv.mu.Unlock()
		return c.id, false, nil
	}
	rv.mu.Unlock()

	id, err = rv.call(ctx, token)
	if err != nil {
		return kauthn.Identity{}, true, err
	}
	ttl := ReviewTTL
	if claims, cerr := upstream.UnverifiedClaims(token); cerr == nil && claims.HasExp {
		ttl = min(ttl, claims.Expiry.Sub(now))
	}
	if ttl > 0 {
		rv.mu.Lock()
		if len(rv.cache) >= maxCached {
			clear(rv.cache)
		}
		rv.cache[key] = cached{id: id, expires: now.Add(ttl)}
		rv.mu.Unlock()
	}
	return id, true, nil
}

func (rv *Reviewer) call(ctx context.Context, token string) (kauthn.Identity, error) {
	ctx, cancel := context.WithTimeout(ctx, reviewTimeout)
	defer cancel()
	body := []byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rv.url, bytes.NewReader(body))
	if err != nil {
		return kauthn.Identity{}, fmt.Errorf("%w: %w", ErrReviewUnavailable, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "kaddie-ui/"+rv.d.Version)
	resp, err := rv.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return kauthn.Identity{}, fmt.Errorf("%w: kube-apiserver unreachable: %w", ErrReviewUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReviewBody))
	if err != nil {
		return kauthn.Identity{}, fmt.Errorf("%w: reading the answer: %w", ErrReviewUnavailable, err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return kauthn.Identity{}, ErrTokenRejected
	case resp.StatusCode == http.StatusForbidden:
		return kauthn.Identity{}, fmt.Errorf("%w: the kube-apiserver forbids SelfSubjectReview (system:basic-user grants it to every authenticated user)", ErrReviewUnavailable)
	case resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK:
		return kauthn.Identity{}, fmt.Errorf("%w: SelfSubjectReview answered HTTP %d (it needs Kubernetes 1.28 or later)", ErrReviewUnavailable, resp.StatusCode)
	}
	var out struct {
		Status struct {
			UserInfo struct {
				Username string              `json:"username"`
				UID      string              `json:"uid"`
				Groups   []string            `json:"groups"`
				Extra    map[string][]string `json:"extra"`
			} `json:"userInfo"`
		} `json:"status"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return kauthn.Identity{}, fmt.Errorf("%w: SelfSubjectReview answered something that is not JSON", ErrReviewUnavailable)
	}
	u := out.Status.UserInfo
	if u.Username == "" {
		return kauthn.Identity{}, ErrTokenRejected
	}
	return kauthn.Identity{Username: u.Username, UID: u.UID, Groups: nonNil(u.Groups), Extra: nonNilMap(u.Extra)}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilMap(m map[string][]string) map[string][]string {
	if m == nil {
		return map[string][]string{}
	}
	return m
}

// Viewer is a signed-in person as the kube-apiserver sees them.
type Viewer struct {
	Identity kauthn.Identity
	// Token is the viewer's kube token. It is for the kube-apiserver only
	// (ui §3.5): never log it, never send it to kaddie-sessions.
	Token string
}

// BearerToken returns the one bearer token of r's Authorization header.
func BearerToken(r *http.Request) (string, bool) {
	vals := r.Header.Values("Authorization")
	if len(vals) != 1 {
		return "", false
	}
	scheme, tok, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" || strings.ContainsAny(tok, " \t,") {
		return "", false
	}
	return tok, true
}

// Authenticate identifies the viewer of r. When it cannot it writes the error
// envelope (401 Unauthenticated for a missing, expired or revoked token, 502
// UpstreamError when the review itself failed) and returns false; the caller
// then sends nothing upstream.
func (rv *Reviewer) Authenticate(w http.ResponseWriter, r *http.Request) (Viewer, bool) {
	token, ok := BearerToken(r)
	if !ok {
		server.WriteError(w, r, http.StatusUnauthorized, server.CodeUnauthenticated, "send the kube token as one Authorization: Bearer header; sign in again")
		return Viewer{}, false
	}
	id, called, err := rv.Review(r.Context(), token)
	if called {
		server.Annotate(r).Upstream = "kube"
	}
	switch {
	case errors.Is(err, ErrTokenRejected):
		server.WriteError(w, r, http.StatusUnauthorized, server.CodeUnauthenticated, "the kube-apiserver does not accept your token (expired or revoked); sign in again")
		return Viewer{}, false
	case err != nil:
		server.WriteError(w, r, http.StatusBadGateway, server.CodeUpstreamError, err.Error())
		return Viewer{}, false
	}
	server.Annotate(r).User = id.Username
	return Viewer{Identity: id, Token: token}, true
}
