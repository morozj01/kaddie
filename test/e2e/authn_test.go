//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/morozj01/kaddie/pkg/authn"
)

type recordingAccessReviewer struct {
	inner authn.AccessReviewer
	mu    sync.Mutex
	specs []authzv1.SubjectAccessReviewSpec
}

func (r *recordingAccessReviewer) Review(ctx context.Context, spec authzv1.SubjectAccessReviewSpec) (bool, error) {
	r.mu.Lock()
	r.specs = append(r.specs, spec)
	r.mu.Unlock()
	return r.inner.Review(ctx, spec)
}

// TestHT15_AssertionSubjectEqualsAuditedSubject builds an assertion from the
// SelfSubjectReview of an OIDC user's kube token, as kaddie-ui does, and
// checks that the subject kaddie-sessions puts in its SubjectAccessReview is
// the subject the kube-apiserver's audit log records for that token, with the
// issuer's username and group prefixes applied.
func TestHT15_AssertionSubjectEqualsAuditedSubject(t *testing.T) {
	email := fmt.Sprintf("ht15-%d@example.com", time.Now().UnixNano())
	token := oidcToken(t, email, "devs", "sre")

	cs, err := kubernetes.NewForConfig(tokenConfig(token))
	if err != nil {
		t.Fatal(err)
	}
	review, err := cs.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("SelfSubjectReview: %v", err)
	}
	info := review.Status.UserInfo
	extra := map[string][]string{}
	for k, v := range info.Extra {
		extra[k] = v
	}
	asserted, err := authn.EncodeAssertion(authn.Identity{Username: info.Username, UID: info.UID, Groups: info.Groups, Extra: extra})
	if err != nil {
		t.Fatal(err)
	}
	id, err := authn.DecodeAssertion(asserted)
	if err != nil {
		t.Fatal(err)
	}

	rec := &recordingAccessReviewer{inner: authn.NewKubeAccessReviewer(clientset)}
	if err := authn.NewAuthorizer(authn.AuthorizerConfig{Reviewer: rec}).Allow(ctx, id, "get"); errors.Is(err, authn.ErrAuthorizerUnavailable) {
		t.Fatalf("Allow: %v", err)
	}
	if len(rec.specs) != 1 {
		t.Fatalf("SubjectAccessReviews made = %d, want 1", len(rec.specs))
	}
	sar := rec.specs[0]

	wantUser := oidcInfo.UsernamePrefix + email
	if sar.User != wantUser {
		t.Fatalf("SAR user = %q, want the prefixed %q", sar.User, wantUser)
	}
	events := auditEvents(t, func(e auditEvent) bool {
		return e.Verb == "create" && e.User.Username == wantUser && e.ObjectRef != nil && e.ObjectRef.Resource == "selfsubjectreviews"
	}, 1)
	if len(events) == 0 {
		t.Fatalf("no audit event for the SelfSubjectReview of %s", wantUser)
	}
	audited := events[0].User

	if sar.User != audited.Username || sar.UID != audited.UID {
		t.Errorf("SAR subject user/uid = %q/%q, audit log = %q/%q", sar.User, sar.UID, audited.Username, audited.UID)
	}
	if !reflect.DeepEqual(sar.Groups, audited.Groups) {
		t.Errorf("SAR groups = %v, audit log = %v", sar.Groups, audited.Groups)
	}
	sarExtra := map[string][]string{}
	for k, v := range sar.Extra {
		sarExtra[k] = v
	}
	auditedExtra := audited.Extra
	if auditedExtra == nil {
		auditedExtra = map[string][]string{}
	}
	if !reflect.DeepEqual(sarExtra, auditedExtra) {
		t.Errorf("SAR extra = %v, audit log = %v", sarExtra, auditedExtra)
	}
	for _, g := range []string{oidcInfo.GroupsPrefix + "devs", oidcInfo.GroupsPrefix + "sre"} {
		if !slices.Contains(sar.Groups, g) {
			t.Errorf("SAR groups %v lack the prefixed %q", sar.Groups, g)
		}
	}
}
