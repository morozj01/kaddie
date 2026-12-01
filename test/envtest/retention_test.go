//go:build envtest

package envtest

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/morozj01/kaddie/pkg/apis/v1alpha1"
	"github.com/morozj01/kaddie/pkg/sessions/retention"
)

func retentionProposal(name string) *v1alpha1.SREProposal {
	return &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: systemNamespace},
		Spec: v1alpha1.SREProposalSpec{
			Type: v1alpha1.ProposalTypeAPI,
			API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{{RequestFields: v1alpha1.RequestFields{
				Verb: "patch", APIVersion: "v1", Resource: "secrets", Namespace: "payments", Name: "db",
				PatchType: v1alpha1.PatchTypeMergePatch, Body: `{"data":{"k":"dg=="}}`,
			}}}},
			Justification: "envtest",
		},
	}
}

func dismiss(t *testing.T, name string, at time.Time) {
	t.Helper()
	p := &v1alpha1.SREProposal{}
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, p); err != nil {
		t.Fatal(err)
	}
	when := metav1.NewTime(at)
	p.Status.Execution = &v1alpha1.ExecutionStatus{Phase: "Dismissed", ActedBy: "operator@example.com", ActedAt: &when}
	if err := k8s.Status().Update(ctx, p); err != nil {
		t.Fatal(err)
	}
}

func exists(t *testing.T, name string) bool {
	t.Helper()
	err := k8s.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, &v1alpha1.SREProposal{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

func cleanRetentionProposals(t *testing.T, names ...string) {
	t.Helper()
	t.Cleanup(func() {
		for _, n := range names {
			_ = k8s.Delete(ctx, &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: systemNamespace}})
		}
	})
}

// TestRetention_T46_DeletesClosedKeepsOpen runs the retention pass against a
// real 1.28 kube-apiserver: a proposal dismissed through the status
// subresource past retention is deleted, a recently dismissed one and an open
// one that patches a Secret stay.
func TestRetention_T46_DeletesClosedKeepsOpen(t *testing.T) {
	names := []string{"ret-old-dismissed", "ret-new-dismissed", "ret-open-high-risk"}
	cleanRetentionProposals(t, names...)
	for _, n := range names {
		if err := k8s.Create(ctx, retentionProposal(n)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	dismiss(t, "ret-old-dismissed", now.Add(-2*time.Hour))
	dismiss(t, "ret-new-dismissed", now.Add(-time.Minute))

	r := &retention.Proposals{
		Client: k8s, Retention: time.Hour,
		Deleted: retention.NewDeletedCounter(), Now: func() time.Time { return now },
	}
	res, err := r.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || res.AlreadyGone != 0 {
		t.Fatalf("result = %+v, want exactly one deletion", res)
	}
	for name, want := range map[string]bool{"ret-old-dismissed": false, "ret-new-dismissed": true, "ret-open-high-risk": true} {
		if got := exists(t, name); got != want {
			t.Errorf("%s exists = %v, want %v", name, got, want)
		}
	}

	r.Now = func() time.Time { return now.Add(100 * 24 * time.Hour) }
	if _, err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(t, "ret-new-dismissed") || !exists(t, "ret-open-high-risk") {
		t.Fatal("after retention elapsed the dismissed proposal must go and the open one stay")
	}
}

// TestRetention_T46_ReplacedProposalSurvivesUIDPrecondition replaces a closed
// proposal with a new one of the same name between the pass's list and its
// delete. The API server must reject the delete on the old UID.
func TestRetention_T46_ReplacedProposalSurvivesUIDPrecondition(t *testing.T) {
	const name = "ret-replaced"
	cleanRetentionProposals(t, name)
	if err := k8s.Create(ctx, retentionProposal(name)); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	dismiss(t, name, now.Add(-2*time.Hour))

	racing, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	var replacedUID string
	c := interceptor.NewClient(racing, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if err := c.Delete(ctx, retentionProposal(name)); err != nil {
				t.Fatal(err)
			}
			fresh := retentionProposal(name)
			if err := c.Create(ctx, fresh); err != nil {
				t.Fatal(err)
			}
			replacedUID = string(fresh.UID)
			return c.Delete(ctx, obj, opts...)
		},
	})
	r := &retention.Proposals{Client: c, Retention: time.Hour, Deleted: retention.NewDeletedCounter(), Now: func() time.Time { return now }}
	res, err := r.Run(ctx)
	if err != nil {
		t.Fatalf("a precondition conflict must not be an error: %v", err)
	}
	if res.Deleted != 0 || res.AlreadyGone != 1 {
		t.Fatalf("result = %+v, want the delete counted as already gone", res)
	}
	live := &v1alpha1.SREProposal{}
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, live); err != nil {
		t.Fatalf("the replacement was deleted: %v", err)
	}
	if string(live.UID) != replacedUID {
		t.Fatalf("live UID %s, want the replacement %s", live.UID, replacedUID)
	}
}
