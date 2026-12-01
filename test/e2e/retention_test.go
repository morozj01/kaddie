//go:build e2e

package e2e

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/morozj01/kaddie/pkg/apis/v1alpha1"
	"github.com/morozj01/kaddie/pkg/sessions/retention"
)

const retentionQuota = 5

func newHighRiskProposal() *v1.SREProposal {
	p := newAPIProposal()
	p.Spec.API.Requests[0].RequestFields = v1.RequestFields{
		Verb: "patch", APIVersion: "v1", Resource: "secrets", Namespace: "payments", Name: "db",
		PatchType: v1.PatchTypeMergePatch, Body: `{"data":{"password":"eA=="}}`,
	}
	p.Spec.RiskExplanation = "e2e: patches a Secret"
	return p
}

// asKaddieSessions is the admin connection impersonating kaddie-sessions, so
// the pass is limited to what that identity's ClusterRole grants.
func asKaddieSessions(t *testing.T) client.Client {
	t.Helper()
	cfg := rest.CopyConfig(adminConfig)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: saName("kaddie-sessions")}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func fillQuota(t *testing.T, tools client.Client) []client.ObjectKey {
	t.Helper()
	var keys []client.ObjectKey
	for i := range retentionQuota {
		p := newHighRiskProposal()
		if err := tools.Create(ctx, p); err != nil {
			t.Fatalf("proposal %d of %d rejected: %v", i+1, retentionQuota, err)
		}
		keys = append(keys, client.ObjectKeyFromObject(p))
	}
	requireQuotaRefusal(t, tools)
	return keys
}

func requireQuotaRefusal(t *testing.T, tools client.Client) {
	t.Helper()
	err := tools.Create(ctx, newHighRiskProposal())
	if err == nil {
		t.Fatal("a proposal was admitted past a full quota")
	}
	if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "exceeded quota") {
		t.Fatalf("create past a full quota: %v, want a quota rejection", err)
	}
}

// requireCreatesSucceedAgain waits for the quota controller to see the
// deletions, then creates proposals until the quota is full again.
func requireCreatesSucceedAgain(t *testing.T, tools client.Client, freed int) {
	t.Helper()
	created := 0
	err := wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(context.Context) (bool, error) {
		for created < freed {
			err := tools.Create(ctx, newHighRiskProposal())
			if apierrors.IsForbidden(err) && strings.Contains(err.Error(), "exceeded quota") {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			created++
		}
		return true, nil
	})
	if err != nil {
		t.Fatalf("after retention freed %d slots, %d creates succeeded: %v", freed, created, err)
	}
	requireQuotaRefusal(t, tools)
}

func existing(t *testing.T) map[string]*v1.SREProposal {
	t.Helper()
	var list v1.SREProposalList
	if err := admin.List(ctx, &list, client.InNamespace(systemNamespace)); err != nil {
		t.Fatal(err)
	}
	out := map[string]*v1.SREProposal{}
	for i := range list.Items {
		out[list.Items[i].Name] = &list.Items[i]
	}
	return out
}

// TestT46_RetentionFreesQuota fills count/sreproposals with high-risk
// proposals, dismisses some as an operator, and runs the retention pass as
// kaddie-sessions. Inside the retention window nothing is deleted; once it has
// passed, only the dismissed proposals go and creates succeed again.
func TestT46_RetentionFreesQuota(t *testing.T) {
	restoreChart(t)
	installChart(t, "--set", "proposals.quota="+strconv.Itoa(retentionQuota))
	deleteAllProposals(t)
	t.Cleanup(func() { deleteAllProposals(t) })

	tools := asServiceAccount(t, "kaddie-tools")
	keys := fillQuota(t, tools)

	const dismissed = 2
	op := operator(t)
	acted := metav1.Now()
	for _, key := range keys[:dismissed] {
		p := &v1.SREProposal{}
		if err := admin.Get(ctx, key, p); err != nil {
			t.Fatal(err)
		}
		p.Status.Execution = &v1.ExecutionStatus{Phase: "Dismissed", ActedBy: "operator@example.com", ActedAt: &acted}
		if err := op.Status().Update(ctx, p); err != nil {
			t.Fatalf("operator dismissing %s: %v", key.Name, err)
		}
	}

	sessions := asKaddieSessions(t)
	if err := sessions.Create(ctx, newHighRiskProposal()); !apierrors.IsForbidden(err) {
		t.Fatalf("kaddie-sessions created a proposal: err = %v, want Forbidden", err)
	}

	const window = time.Hour
	now := time.Now()
	pass := &retention.Proposals{
		Client: sessions, Retention: window, Deleted: retention.NewDeletedCounter(),
		Now: func() time.Time { return now },
	}
	res, err := pass.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 0 || len(existing(t)) != retentionQuota {
		t.Fatalf("inside the retention window: result %+v, %d proposals; nothing may be deleted", res, len(existing(t)))
	}
	requireQuotaRefusal(t, tools)

	now = now.Add(window + time.Minute)
	if res, err = pass.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if res.Deleted != dismissed {
		t.Fatalf("after the window: result %+v, want %d deleted", res, dismissed)
	}
	left := existing(t)
	if len(left) != retentionQuota-dismissed {
		t.Fatalf("%d proposals left, want %d", len(left), retentionQuota-dismissed)
	}
	for _, key := range keys[dismissed:] {
		if left[key.Name] == nil {
			t.Errorf("open high-risk proposal %s was deleted", key.Name)
		}
	}
	requireCreatesSucceedAgain(t, tools, dismissed)
}

// TestT46_ExpiryFreesQuota is the expiry half of T46: with an expiry set,
// open high-risk proposals stay until they expire, then retention removes them
// and creates succeed again.
func TestT46_ExpiryFreesQuota(t *testing.T) {
	restoreChart(t)
	installChart(t, "--set", "proposals.quota="+strconv.Itoa(retentionQuota))
	deleteAllProposals(t)
	t.Cleanup(func() { deleteAllProposals(t) })

	tools := asServiceAccount(t, "kaddie-tools")
	fillQuota(t, tools)

	const expiry = time.Hour
	now := time.Now()
	pass := &retention.Proposals{
		Client: asKaddieSessions(t), Expiry: expiry, Deleted: retention.NewDeletedCounter(),
		Now: func() time.Time { return now },
	}
	res, err := pass.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 0 || len(existing(t)) != retentionQuota {
		t.Fatalf("before expiry: result %+v, %d proposals; none may be deleted", res, len(existing(t)))
	}

	now = now.Add(expiry + time.Minute)
	if res, err = pass.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if res.Deleted != retentionQuota || len(existing(t)) != 0 {
		t.Fatalf("after expiry: result %+v, %d proposals left; want all %d removed", res, len(existing(t)), retentionQuota)
	}
	requireCreatesSucceedAgain(t, tools, retentionQuota)
}
