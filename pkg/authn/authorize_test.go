package authn

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	authzv1 "k8s.io/api/authorization/v1"
)

type authzFixture struct {
	rev *FakeAccessReviewer
	clk *clock
	m   *Metrics
	log *logSink
	z   *Authorizer
}

func newAuthzFixture(decide func(authzv1.SubjectAccessReviewSpec) (bool, error)) *authzFixture {
	f := &authzFixture{rev: &FakeAccessReviewer{Decide: decide}, clk: newClock(), m: NewMetrics(), log: &logSink{}}
	f.z = NewAuthorizer(AuthorizerConfig{Reviewer: f.rev, TTL: time.Minute, Now: f.clk.Now, Metrics: f.m, Log: f.log.logger()})
	return f
}

// rbac models RBAC for the virtual resource: user -> sresessions verbs.
func rbac(grants map[string][]string) func(authzv1.SubjectAccessReviewSpec) (bool, error) {
	return func(s authzv1.SubjectAccessReviewSpec) (bool, error) {
		a := s.ResourceAttributes
		if a == nil || a.Group != "kaddie.org" || a.Resource != "sresessions" || a.Subresource != "" || a.Namespace != "" {
			return false, nil
		}
		return slices.Contains(grants[s.User], a.Verb), nil
	}
}

func TestHT12_SessionVerbsFollowTheRoleTable(t *testing.T) {
	grants := map[string][]string{
		"viewer":   {"get", "list"},
		"starter":  {"create"},
		"deleter":  {"delete"},
		"operator": {"create", "get", "list", "delete"},
	}
	f := newAuthzFixture(rbac(grants))
	verbs := []string{"create", "get", "list", "delete"}
	for _, user := range []string{"viewer", "starter", "deleter", "operator", "nobody"} {
		for _, verb := range verbs {
			err := f.z.Allow(t.Context(), Identity{Username: user}, verb)
			want := slices.Contains(grants[user], verb)
			if want && err != nil {
				t.Errorf("%s %s: %v, want allowed", user, verb, err)
			}
			if !want && !errors.Is(err, ErrForbidden) {
				t.Errorf("%s %s: err = %v, want ErrForbidden", user, verb, err)
			}
		}
	}
}

func TestAllow_SendsTheAssertedIdentityAndAttributes(t *testing.T) {
	f := newAuthzFixture(func(authzv1.SubjectAccessReviewSpec) (bool, error) { return true, nil })
	id := Identity{Username: "oidc:alice", UID: "u-9", Groups: []string{"oidc:sre", "system:authenticated"}, Extra: map[string][]string{"k": {"v1", "v2"}}}
	if err := f.z.Allow(t.Context(), id, "create"); err != nil {
		t.Fatal(err)
	}
	want := authzv1.SubjectAccessReviewSpec{
		User: "oidc:alice", UID: "u-9", Groups: []string{"oidc:sre", "system:authenticated"},
		Extra:              map[string]authzv1.ExtraValue{"k": {"v1", "v2"}},
		ResourceAttributes: &authzv1.ResourceAttributes{Group: "kaddie.org", Resource: "sresessions", Verb: "create"},
	}
	if got := f.rev.Calls(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("SubjectAccessReview spec = %+v, want %+v", got, want)
	}
	wantCount(t, f.m, MethodSAR, OutcomeOK, 1)
}

func TestAllow_DenialIsCountedAndAudited(t *testing.T) {
	f := newAuthzFixture(nil)
	err := f.z.Allow(t.Context(), Identity{Username: "mallory", UID: "u-1"}, "delete")
	if !errors.Is(err, ErrForbidden) || Code(err) != "Forbidden" {
		t.Fatalf("err = %v", err)
	}
	wantCount(t, f.m, MethodSAR, OutcomeRejected, 1)
	logs := f.log.String()
	for _, want := range []string{`"audit":true`, `"event":"access.denied"`, `"actor":"human:mallory"`, `"verb":"delete"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("audit log lacks %s:\n%s", want, logs)
		}
	}
}

func TestAuthorizer_ReviewErrorDeniesAndIsNeverCached(t *testing.T) {
	var fail bool
	f := newAuthzFixture(func(authzv1.SubjectAccessReviewSpec) (bool, error) {
		if fail {
			return true, errors.New("apiserver down")
		}
		return true, nil
	})
	id := Identity{Username: "alice"}
	if err := f.z.Allow(t.Context(), id, "get"); err != nil {
		t.Fatal(err)
	}
	f.clk.Advance(2 * time.Minute)
	fail = true
	if err := f.z.Allow(t.Context(), id, "get"); !errors.Is(err, ErrAuthorizerUnavailable) {
		t.Errorf("Allow with a failing review: err = %v, want ErrAuthorizerUnavailable", err)
	}
	if err := f.z.Visible(t.Context(), id, "ses_1", []string{"a"}, false); !errors.Is(err, ErrAuthorizerUnavailable) {
		t.Errorf("Visible with a failing review: err = %v, want ErrAuthorizerUnavailable", err)
	}
	wantCount(t, f.m, MethodSAR, OutcomeUnavailable, 2)
	fail = false
	if err := f.z.Allow(t.Context(), id, "get"); err != nil {
		t.Errorf("after recovery: %v", err)
	}
	if got := testutil.ToFloat64(f.m.VisibilityDenied); got != 0 {
		t.Errorf("visibility_denied_total = %v for an unavailable authorizer, want 0", got)
	}
}

func TestAuthorizer_CacheKeyedByFullIdentity(t *testing.T) {
	groupsAllowed := func(s authzv1.SubjectAccessReviewSpec) (bool, error) {
		return slices.Contains(s.Groups, "sre"), nil
	}
	f := newAuthzFixture(groupsAllowed)
	base := Identity{Username: "alice", UID: "1", Groups: []string{"sre"}, Extra: map[string][]string{"k": {"v"}}}
	variants := map[string]func(Identity) Identity{
		"group removed": func(i Identity) Identity { i.Groups = []string{"dev"}; return i },
		"uid changed":   func(i Identity) Identity { i.UID = "2"; return i },
		"extra changed": func(i Identity) Identity { i.Extra = map[string][]string{"k": {"other"}}; return i },
		"other user":    func(i Identity) Identity { i.Username = "bob"; return i },
	}

	if err := f.z.Allow(t.Context(), base, "get"); err != nil {
		t.Fatal(err)
	}
	if err := f.z.Allow(t.Context(), base, "get"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.rev.Calls()); n != 1 {
		t.Fatalf("reviews for two identical requests = %d, want 1", n)
	}
	for name, mutate := range variants {
		before := len(f.rev.Calls())
		_ = f.z.Allow(t.Context(), mutate(base), "get")
		if len(f.rev.Calls()) != before+1 {
			t.Errorf("%s: no fresh review; another identity's cache entry was reused", name)
		}
	}
	if err := f.z.Allow(t.Context(), variants["group removed"](base), "get"); !errors.Is(err, ErrForbidden) {
		t.Errorf("group removed: err = %v, want ErrForbidden, not the cached allow", err)
	}
	before := len(f.rev.Calls())
	_ = f.z.Allow(t.Context(), base, "list")
	if len(f.rev.Calls()) != before+1 {
		t.Error("a different verb reused the get entry")
	}
}

func TestAuthorizer_CacheExpiresAndNeverExceedsSixtySeconds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured time.Duration
		hit, miss  time.Duration
	}{
		{"configured below the cap", 10 * time.Second, 9 * time.Second, 11 * time.Second},
		{"configured above the cap", 10 * time.Minute, 59 * time.Second, 61 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthzFixture(func(authzv1.SubjectAccessReviewSpec) (bool, error) { return true, nil })
			f.z = NewAuthorizer(AuthorizerConfig{Reviewer: f.rev, TTL: tc.configured, Now: f.clk.Now, Metrics: f.m})
			id := Identity{Username: "alice"}
			_ = f.z.Allow(t.Context(), id, "get")
			f.clk.Advance(tc.hit)
			_ = f.z.Allow(t.Context(), id, "get")
			if n := len(f.rev.Calls()); n != 1 {
				t.Errorf("reviews inside the TTL = %d, want 1", n)
			}
			f.clk.Advance(tc.miss - tc.hit)
			_ = f.z.Allow(t.Context(), id, "get")
			if n := len(f.rev.Calls()); n != 2 {
				t.Errorf("reviews after the TTL = %d, want 2", n)
			}
		})
	}
}

// podsLog models "get pods/log" grants: user -> namespaces, where "*" is cluster-wide.
func podsLog(grants map[string][]string) func(authzv1.SubjectAccessReviewSpec) (bool, error) {
	return func(s authzv1.SubjectAccessReviewSpec) (bool, error) {
		a := s.ResourceAttributes
		if a == nil || a.Verb != "get" || a.Resource != "pods" || a.Subresource != "log" || a.Group != "" {
			return false, nil
		}
		g := grants[s.User]
		return slices.Contains(g, "*") || (a.Namespace != "" && slices.Contains(g, a.Namespace)), nil
	}
}

func TestHT13_VisibilityNeedsEveryNamespaceAndClusterWide(t *testing.T) {
	f := newAuthzFixture(podsLog(map[string][]string{
		"ab":    {"a", "b"},
		"a":     {"a"},
		"admin": {"*"},
	}))
	cases := []struct {
		name        string
		user        string
		namespaces  []string
		clusterWide bool
		visible     bool
	}{
		{"a and b, user with both", "ab", []string{"a", "b"}, false, true},
		{"a and b, user with a only", "a", []string{"a", "b"}, false, false},
		{"a and b, cluster-wide admin", "admin", []string{"a", "b"}, false, true},
		{"a only, user with a only", "a", []string{"a"}, false, true},
		{"clusterWide, namespace-scoped user who reads every listed namespace", "ab", []string{"a", "b"}, true, false},
		{"clusterWide with no namespaces, namespace-scoped user", "a", nil, true, false},
		{"clusterWide, admin", "admin", []string{"a", "b"}, true, true},
		{"no namespaces and not clusterWide needs nothing", "nobody", nil, false, true},
		{"no grants at all", "nobody", []string{"a"}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := f.z.Visible(t.Context(), Identity{Username: tc.user}, "ses_1", tc.namespaces, tc.clusterWide)
			switch {
			case tc.visible && err != nil:
				t.Errorf("err = %v, want visible", err)
			case !tc.visible && !errors.Is(err, ErrVisibilityDenied):
				t.Errorf("err = %v, want ErrVisibilityDenied", err)
			}
		})
	}
}

func TestVisible_ReviewsOnePodsLogCheckPerNamespaceAndOneClusterWide(t *testing.T) {
	f := newAuthzFixture(func(authzv1.SubjectAccessReviewSpec) (bool, error) { return true, nil })
	if err := f.z.Visible(t.Context(), Identity{Username: "u", UID: "7", Groups: []string{"g"}}, "ses_1", []string{"b", "a", "b"}, true); err != nil {
		t.Fatal(err)
	}
	var got []authzv1.ResourceAttributes
	for _, c := range f.rev.Calls() {
		if c.User != "u" || c.UID != "7" || !slices.Equal(c.Groups, []string{"g"}) {
			t.Errorf("review for another subject: %+v", c)
		}
		got = append(got, *c.ResourceAttributes)
	}
	want := []authzv1.ResourceAttributes{
		{Verb: "get", Resource: "pods", Subresource: "log"},
		{Verb: "get", Resource: "pods", Subresource: "log", Namespace: "a"},
		{Verb: "get", Resource: "pods", Subresource: "log", Namespace: "b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reviewed attributes = %+v, want %+v", got, want)
	}
}

func TestVisible_DenialIsCountedAndAudited(t *testing.T) {
	f := newAuthzFixture(podsLog(map[string][]string{"a": {"a"}}))
	for range 2 {
		if err := f.z.Visible(t.Context(), Identity{Username: "a"}, "ses_42", []string{"a", "b"}, false); !errors.Is(err, ErrVisibilityDenied) {
			t.Fatal(err)
		}
	}
	if got := testutil.ToFloat64(f.m.VisibilityDenied); got != 2 {
		t.Errorf("visibility_denied_total = %v, want 2", got)
	}
	logs := f.log.String()
	for _, want := range []string{`"audit":true`, `"event":"access.denied"`, `"sessionId":"ses_42"`, `"actor":"human:a"`, `"namespace":"b"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("audit log lacks %s:\n%s", want, logs)
		}
	}
}

func TestVisible_StopsAtTheFirstDenial(t *testing.T) {
	f := newAuthzFixture(nil)
	_ = f.z.Visible(t.Context(), Identity{Username: "u"}, "ses_1", []string{"a", "b", "c"}, false)
	if n := len(f.rev.Calls()); n != 1 {
		t.Errorf("reviews = %d, want 1", n)
	}
}

func TestVisible_ResultsAreCachedPerIdentityAndNamespace(t *testing.T) {
	f := newAuthzFixture(podsLog(map[string][]string{"a": {"a"}}))
	_ = f.z.Visible(t.Context(), Identity{Username: "a"}, "ses_1", []string{"a"}, false)
	_ = f.z.Visible(t.Context(), Identity{Username: "a"}, "ses_2", []string{"a"}, false)
	if n := len(f.rev.Calls()); n != 1 {
		t.Errorf("reviews for the same user and namespace = %d, want 1", n)
	}
	_ = f.z.Visible(t.Context(), Identity{Username: "a", Groups: []string{"new"}}, "ses_1", []string{"a"}, false)
	if n := len(f.rev.Calls()); n != 2 {
		t.Errorf("a group change reused the old entry: %d reviews, want 2", n)
	}
}
