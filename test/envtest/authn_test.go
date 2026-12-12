//go:build envtest

package envtest

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/authn"
)

func authnClientset(t *testing.T) kubernetes.Interface {
	t.Helper()
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func ensureNamespace(t *testing.T, name string) {
	t.Helper()
	err := k8s.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func ensureServiceAccount(t *testing.T, namespace, name string) {
	t.Helper()
	ensureNamespace(t, namespace)
	err := k8s.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

// saToken requests a ten-minute token for the ServiceAccount. No audiences
// means the API server's default audience.
func saToken(t *testing.T, cs kubernetes.Interface, namespace, name string, audiences ...string) string {
	t.Helper()
	exp := int64(600)
	tr, err := cs.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, name, &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{Audiences: audiences, ExpirationSeconds: &exp},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("token for %s/%s: %v", namespace, name, err)
	}
	return tr.Status.Token
}

func TestAuthn_TokenReviewHonoursAudiences(t *testing.T) {
	cs := authnClientset(t)
	for _, sa := range []string{"kaddie-agent", "kaddie-ui", "kaddie-tools"} {
		ensureServiceAccount(t, systemNamespace, sa)
	}
	ensureServiceAccount(t, "authn-other", "kaddie-agent")

	a := authn.NewAuthenticator(authn.AuthenticatorConfig{Reviewer: authn.NewKubeTokenReviewer(cs), TTL: 0})
	alice, err := authn.EncodeAssertion(authn.Identity{Username: "oidc:alice", Groups: []string{"oidc:sre"}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(token string, route authn.RouteClass, assertion string) (authn.Principal, error) {
		r := httptest.NewRequest(http.MethodGet, "/v1/x", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		if assertion != "" {
			r.Header.Set(authn.AssertionHeader, assertion)
		}
		return a.Authenticate(ctx, r, route)
	}

	agent := saToken(t, cs, systemNamespace, "kaddie-agent", authn.Audience)
	ui := saToken(t, cs, systemNamespace, "kaddie-ui", authn.Audience)

	if p, err := call(agent, authn.RouteAgent, ""); err != nil || p.Caller != authn.CallerAgent {
		t.Errorf("kaddie-agent token for audience kaddie-sessions: %+v, %v", p, err)
	}
	if p, err := call(ui, authn.RouteHuman, alice); err != nil || p.Caller != authn.CallerUI || p.Human == nil || p.Human.Username != "oidc:alice" {
		t.Errorf("kaddie-ui token with an assertion: %+v, %v", p, err)
	}
	both := saToken(t, cs, systemNamespace, "kaddie-agent", authn.Audience, "kaddie-tools")
	if _, err := call(both, authn.RouteAgent, ""); err != nil {
		t.Errorf("token for kaddie-sessions and kaddie-tools: %v", err)
	}

	rejected := map[string]string{
		"default audience":           saToken(t, cs, systemNamespace, "kaddie-agent"),
		"kaddie-tools audience":      saToken(t, cs, systemNamespace, "kaddie-agent", "kaddie-tools"),
		"ui default audience":        saToken(t, cs, systemNamespace, "kaddie-ui"),
		"other ServiceAccount":       saToken(t, cs, systemNamespace, "kaddie-tools", authn.Audience),
		"same name, other namespace": saToken(t, cs, "authn-other", "kaddie-agent", authn.Audience),
		"tampered signature":         agent[:len(agent)-4] + "AAAA",
		"garbage":                    "not-a-jwt",
	}
	for name, tok := range rejected {
		for _, route := range []authn.RouteClass{authn.RouteAgent, authn.RouteHuman} {
			if _, err := call(tok, route, alice); !errors.Is(err, authn.ErrUnauthenticated) {
				t.Errorf("%s on route %d: err = %v, want ErrUnauthenticated", name, route, err)
			}
		}
	}
	if _, err := call(ui, authn.RouteAgent, ""); !errors.Is(err, authn.ErrForbidden) {
		t.Errorf("kaddie-ui on an agent route: err = %v, want ErrForbidden", err)
	}
	if _, err := call(agent, authn.RouteHuman, alice); !errors.Is(err, authn.ErrForbidden) {
		t.Errorf("kaddie-agent presenting an assertion: err = %v, want ErrForbidden", err)
	}
}

func TestAuthn_SubjectAccessReviewAgainstRBAC(t *testing.T) {
	cs := authnClientset(t)
	for _, ns := range []string{"authn-a", "authn-b"} {
		ensureNamespace(t, ns)
	}
	roles := []*rbacv1.ClusterRole{
		{ObjectMeta: metav1.ObjectMeta{Name: "authn-session-use"}, Rules: []rbacv1.PolicyRule{{APIGroups: []string{"kaddie.org"}, Resources: []string{"sresessions"}, Verbs: []string{"create", "get", "list"}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "authn-session-delete"}, Rules: []rbacv1.PolicyRule{{APIGroups: []string{"kaddie.org"}, Resources: []string{"sresessions"}, Verbs: []string{"delete"}}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "authn-pod-logs"}, Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get"}}}},
	}
	for _, r := range roles {
		if err := k8s.Create(ctx, r); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
	user := func(n string) rbacv1.Subject {
		return rbacv1.Subject{Kind: "User", APIGroup: rbacv1.GroupName, Name: n}
	}
	group := func(n string) rbacv1.Subject {
		return rbacv1.Subject{Kind: "Group", APIGroup: rbacv1.GroupName, Name: n}
	}
	clusterBind := func(name, role string, s rbacv1.Subject) *rbacv1.ClusterRoleBinding {
		return &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name}, Subjects: []rbacv1.Subject{s},
			RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role}}
	}
	nsBind := func(name, ns, role string, s rbacv1.Subject) *rbacv1.RoleBinding {
		return &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Subjects: []rbacv1.Subject{s},
			RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role}}
	}
	bindings := []client.Object{
		clusterBind("authn-alice-use", "authn-session-use", user("oidc:alice")),
		clusterBind("authn-carol-use", "authn-session-use", user("oidc:carol")),
		clusterBind("authn-ops-use", "authn-session-use", group("oidc:ops")),
		clusterBind("authn-ops-delete", "authn-session-delete", group("oidc:ops")),
		clusterBind("authn-ops-logs", "authn-pod-logs", group("oidc:ops")),
		nsBind("authn-alice-a", "authn-a", "authn-pod-logs", user("oidc:alice")),
		nsBind("authn-alice-b", "authn-b", "authn-pod-logs", user("oidc:alice")),
		nsBind("authn-carol-a", "authn-a", "authn-pod-logs", user("oidc:carol")),
	}
	for _, b := range bindings {
		if err := k8s.Create(ctx, b); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}

	z := authn.NewAuthorizer(authn.AuthorizerConfig{Reviewer: authn.NewKubeAccessReviewer(cs)})
	alice := authn.Identity{Username: "oidc:alice", UID: "uid-alice", Groups: []string{"oidc:devs"}}
	carol := authn.Identity{Username: "oidc:carol", Groups: []string{"oidc:devs"}}
	ops := authn.Identity{Username: "oidc:grace", Groups: []string{"oidc:ops", "system:authenticated"}}
	nobody := authn.Identity{Username: "oidc:nobody", Groups: []string{"oidc:devs"}}

	allowed := map[string][]string{
		"oidc:alice": {"create", "get", "list"},
		"oidc:carol": {"create", "get", "list"},
		"oidc:grace": {"create", "get", "list", "delete"},
	}
	for _, id := range []authn.Identity{alice, carol, ops, nobody} {
		for _, verb := range []string{"create", "get", "list", "delete"} {
			err := z.Allow(ctx, id, verb)
			if want := slices.Contains(allowed[id.Username], verb); want != (err == nil) {
				t.Errorf("%s %s sresessions: err = %v, want allowed=%v", id.Username, verb, err, want)
			} else if !want && !errors.Is(err, authn.ErrForbidden) {
				t.Errorf("%s %s: err = %v, want ErrForbidden", id.Username, verb, err)
			}
		}
	}

	visible := []struct {
		who         authn.Identity
		namespaces  []string
		clusterWide bool
		want        bool
	}{
		{alice, []string{"authn-a", "authn-b"}, false, true},
		{carol, []string{"authn-a", "authn-b"}, false, false},
		{carol, []string{"authn-a"}, false, true},
		{ops, []string{"authn-a", "authn-b"}, false, true},
		{alice, []string{"authn-a", "authn-b"}, true, false},
		{ops, []string{"authn-a", "authn-b"}, true, true},
		{nobody, []string{"authn-a"}, false, false},
	}
	for _, tc := range visible {
		err := z.Visible(ctx, tc.who, "ses_1", tc.namespaces, tc.clusterWide)
		if tc.want != (err == nil) {
			t.Errorf("%s namespaces=%v clusterWide=%v: err = %v, want visible=%v", tc.who.Username, tc.namespaces, tc.clusterWide, err, tc.want)
		}
		if !tc.want && !errors.Is(err, authn.ErrVisibilityDenied) {
			t.Errorf("%s: err = %v, want ErrVisibilityDenied", tc.who.Username, err)
		}
	}
}
