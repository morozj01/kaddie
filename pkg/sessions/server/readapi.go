package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/sessions/index"
)

// Human read operations (Session Store §8.4 and §8.5): GetSession,
// FollowSession (follow.go) and ListSessions. Every answer comes from the
// journal; nothing here keeps a copy of a summary. None of them is Guarded, so
// they work in every mode, Halted included.

const (
	defaultGetLimit = 1000
	defaultPageSize = 50
	maxTokenBytes   = 512
)

// ReadConfig holds api.follow and api.list of config.yaml. A zero field takes
// the spec default.
type ReadConfig struct {
	MaxStreamsPerUser int           // 20
	MaxStreams        int           // 1000
	BufferRecords     int           // 1000
	Keepalive         time.Duration // 15 s
	MaxPageSize       int           // 200
	// MaxAccessReviews bounds the uncached reviews one ListSessions call makes.
	MaxAccessReviews int // 200
}

func (c ReadConfig) withDefaults() ReadConfig {
	for _, d := range []struct {
		v *int
		d int
	}{{&c.MaxStreamsPerUser, 20}, {&c.MaxStreams, 1000}, {&c.BufferRecords, 1000}, {&c.MaxPageSize, 200}, {&c.MaxAccessReviews, 200}} {
		if *d.v <= 0 {
			*d.v = d.d
		}
	}
	if c.Keepalive <= 0 {
		c.Keepalive = 15 * time.Second
	}
	return c
}

// readAPI is the state of the read routes: their limits and the followers.
type readAPI struct {
	s   *Server
	cfg ReadConfig
	hub *followHub
}

func init() { registerRoutes((*Server).readRoutes) }

func (s *Server) readRoutes() []Route {
	a := &readAPI{s: s, cfg: s.Read.withDefaults()}
	a.hub = newFollowHub(a.cfg, s.Metrics)
	s.Journal.Observe(a.hub.commit)
	s.reads = a
	return []Route{
		{Method: "GET", Path: "/v1/sessions/{id}", Op: "GetSession", Class: authn.RouteHuman, Authorize: a.allow("get"), Handle: a.getSession},
		{Method: "GET", Path: "/v1/sessions/{id}/follow", Op: "FollowSession", Class: authn.RouteHuman, Authorize: a.allow("get"), Handle: a.followSession},
		{Method: "GET", Path: "/v1/sessions", Op: "ListSessions", Class: authn.RouteHuman, Authorize: a.allow("list"), Handle: a.listSessions},
	}
}

func (a *readAPI) allow(verb string) func(context.Context, authn.Principal, *http.Request) error {
	return func(ctx context.Context, p authn.Principal, _ *http.Request) error {
		return a.s.Authz.Allow(ctx, *p.Human, verb)
	}
}

// visible is the visibility check of §9.4 for one session as summarised.
func (a *readAPI) visible(ctx context.Context, p authn.Principal, sum session.Summary) error {
	return a.s.Authz.Visible(ctx, *p.Human, sum.ID, sum.Namespaces, sum.ClusterWide)
}

// redact removes what a human never needs from a summary before it is served:
// the hash of the current claim's lease token.
func redact(sum session.Summary) session.Summary {
	if sum.CurrentRun != nil {
		sum.CurrentRun.LeaseTokenHash = ""
	}
	return sum
}

// uintParam reads an optional positive-or-zero integer parameter.
func uintParam(q url.Values, name string, def uint64) (uint64, error) {
	v := q.Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0, invalid("%s must be a non-negative integer", name)
	}
	return n, nil
}

type getResponse struct {
	Summary session.Summary   `json:"summary"`
	Records []json.RawMessage `json:"records"`
	// NextSeq is the fromSeq of the next request: the seq of the last record
	// in this page, or fromSeq itself when the page is empty.
	NextSeq uint64 `json:"nextSeq"`
	More    bool   `json:"more"`
}

// getSession serves one page of a session: the summary and the stored lines
// after fromSeq (exclusive, default 0), at most limit records (default and
// ceiling 1000) and 1 MiB. The journal verifies the chain while it reads; a
// break shows as integrity IntegrityFailed in the summary and the data is
// still returned.
func (a *readAPI) getSession(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	q := r.URL.Query()
	fromSeq, err := uintParam(q, "fromSeq", 0)
	if err != nil {
		return err
	}
	limit, err := uintParam(q, "limit", defaultGetLimit)
	if err != nil {
		return err
	}
	if limit == 0 {
		return invalid("limit must be at least 1")
	}
	limit = min(limit, defaultGetLimit)

	id := r.PathValue("id")
	sum, err := a.s.Journal.Summary(id)
	if err != nil {
		return err
	}
	if err := a.visible(r.Context(), p, sum); err != nil {
		return err
	}
	page, err := a.s.Journal.Read(r.Context(), id, fromSeq+1, int(limit), readPageBytes)
	if err != nil {
		return err
	}
	after, err := a.s.Journal.Summary(id)
	if err != nil {
		return err
	}
	if grew(scopeOf(sum), after) {
		if err := a.visible(r.Context(), p, after); err != nil {
			return err
		}
	}
	resp := getResponse{Summary: redact(after), Records: make([]json.RawMessage, len(page.Lines)), NextSeq: fromSeq, More: page.More}
	for i, l := range page.Lines {
		resp.Records[i] = l
	}
	if n := len(page.Records); n > 0 {
		resp.NextSeq = page.Records[n-1].Seq
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

// scope is what visibility depends on: the namespaces a session touched and
// whether it went cluster-wide.
type scope struct {
	namespaces  []string
	clusterWide bool
}

func scopeOf(s session.Summary) scope {
	return scope{namespaces: slices.Clone(s.Namespaces), clusterWide: s.ClusterWide}
}

// grew reports whether s reaches beyond what was checked.
func grew(checked scope, s session.Summary) bool {
	if s.ClusterWide && !checked.clusterWide {
		return true
	}
	for _, ns := range s.Namespaces {
		if !slices.Contains(checked.namespaces, ns) {
			return true
		}
	}
	return false
}

// listFilterParams are the filter parameters of ListSessions. Any other
// parameter is refused, because one that is silently ignored would widen what
// the caller meant to narrow.
var listFilterParams = []string{"source", "trigger", "triggerInstance", "requestedBy", "namespace", "object", "proposal", "from", "to"}

type listQuery struct {
	filter   index.Filter
	pageSize int
	after    *index.Cursor
	// fingerprint ties a page token to the filters it was made under.
	fingerprint string
}

func (a *readAPI) parseList(q url.Values) (listQuery, error) {
	var lq listQuery
	for k, v := range q {
		if k != "pageSize" && k != "pageToken" && !slices.Contains(listFilterParams, k) {
			if k == "state" {
				return lq, invalid("the state filter no longer exists: sessions have no state")
			}
			return lq, invalid("unknown parameter %q", k)
		}
		if len(v) > 1 {
			return lq, invalid("parameter %q given more than once", k)
		}
	}
	f := &lq.filter
	f.Source = session.Source(q.Get("source"))
	if f.Source != "" && !f.Source.Valid() {
		return lq, invalid("source must be Human or Trigger")
	}
	f.Trigger, f.TriggerInstance, f.RequestedBy = q.Get("trigger"), q.Get("triggerInstance"), q.Get("requestedBy")
	f.Namespace, f.Proposal = q.Get("namespace"), q.Get("proposal")
	if v := q.Get("object"); v != "" {
		o, err := ParseObjectFilter(v)
		if err != nil {
			return lq, err
		}
		f.Object = &o
	}
	var err error
	if f.From, err = timeParam(q, "from"); err != nil {
		return lq, err
	}
	if f.To, err = timeParam(q, "to"); err != nil {
		return lq, err
	}

	lq.pageSize = defaultPageSize
	if v := q.Get("pageSize"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return lq, invalid("pageSize must be a positive integer")
		}
		lq.pageSize = n
	}
	lq.pageSize = min(lq.pageSize, a.cfg.MaxPageSize)

	lq.fingerprint = fingerprint(q)
	if v := q.Get("pageToken"); v != "" {
		if lq.after, err = decodePageToken(v, lq.fingerprint); err != nil {
			return lq, err
		}
	}
	return lq, nil
}

func timeParam(q url.Values, name string) (time.Time, error) {
	v := q.Get(name)
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, invalid("%s must be an RFC 3339 time", name)
	}
	return t, nil
}

// ParseObjectFilter reads the object parameter of ListSessions:
// apiGroup/kind/namespace/name, always four segments. The apiGroup of a core
// resource and the namespace of a cluster-scoped object are empty, so
// /Pod/prod/web-1 is a Pod and apps/Deployment/prod/web a Deployment.
// Kubernetes names hold no slash, so no escaping is needed. The match is exact
// on all four fields against the summary's objects.
func ParseObjectFilter(v string) (session.ObjectRef, error) {
	parts := strings.Split(v, "/")
	if len(parts) != 4 || parts[1] == "" || parts[3] == "" {
		return session.ObjectRef{}, invalid("object must be apiGroup/kind/namespace/name with a kind and a name")
	}
	return session.ObjectRef{APIGroup: parts[0], Kind: parts[1], Namespace: parts[2], Name: parts[3]}, nil
}

func fingerprint(q url.Values) string {
	var b strings.Builder
	for _, k := range listFilterParams {
		fmt.Fprintf(&b, "%s=%q;", k, q.Get(k))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// pageToken is the position after the last session a page examined and the
// filters it was made under. It carries a session id and a time that a caller
// who cannot read the session may thereby learn; GetSession already tells
// that caller the session exists (VisibilityDenied), so this adds nothing.
type pageToken struct {
	Cursor      index.Cursor `json:"c"`
	Fingerprint string       `json:"f"`
}

func encodePageToken(c index.Cursor, fp string) string {
	b, _ := json.Marshal(pageToken{Cursor: c, Fingerprint: fp})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodePageToken(s, fp string) (*index.Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(s) > maxTokenBytes {
		return nil, invalid("pageToken is not valid")
	}
	var t pageToken
	if err := json.Unmarshal(b, &t); err != nil || t.Cursor.ID == "" {
		return nil, invalid("pageToken is not valid")
	}
	if t.Fingerprint != fp {
		return nil, invalid("pageToken was made for different filters")
	}
	return &t.Cursor, nil
}

type listResponse struct {
	Sessions      []session.Summary `json:"sessions"`
	NextPageToken string            `json:"nextPageToken,omitempty"`
}

// listSessions walks the journal's summaries most recently active first and
// applies the filters, then the visibility check of §9.4 to each match,
// skipping the sessions that fail it. It stops at pageSize, or once the
// request has made MaxAccessReviews uncached reviews, and returns a token that
// resumes after the last session it examined.
func (a *readAPI) listSessions(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	lq, err := a.parseList(r.URL.Query())
	if err != nil {
		return err
	}
	ctx, reviews := authn.CountReviews(r.Context())
	sums := a.s.Journal.Snapshot()
	index.Order(sums)
	items, next, err := index.Page(sums, lq.filter, lq.after, lq.pageSize, func(s session.Summary) (bool, error) {
		if reviews() >= a.cfg.MaxAccessReviews {
			return false, index.ErrBudget
		}
		switch err := a.visible(ctx, p, s); {
		case err == nil:
			return true, nil
		case errors.Is(err, authn.ErrVisibilityDenied):
			return false, nil
		default:
			return false, err
		}
	})
	if err != nil {
		return err
	}
	resp := listResponse{Sessions: make([]session.Summary, len(items))}
	for i, s := range items {
		resp.Sessions[i] = redact(s)
	}
	if next != nil {
		resp.NextPageToken = encodePageToken(*next, lq.fingerprint)
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}
