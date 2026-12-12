package retention_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/retention"
)

type countingSource struct {
	calls atomic.Int64
	items []session.Summary
}

func (c *countingSource) Snapshot() []session.Summary {
	c.calls.Add(1)
	return c.items
}

func proposalClient(t testing.TB, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func sreProposal(name string, created time.Time, closedAt *time.Time) *v1alpha1.SREProposal {
	p := &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: retention.Namespace, UID: types.UID("uid-" + name),
			CreationTimestamp: metav1.NewTime(created),
		},
		Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeAPI},
	}
	if closedAt != nil {
		at := metav1.NewTime(*closedAt)
		p.Status.Execution = &v1alpha1.ExecutionStatus{Phase: "Executed", ActedAt: &at}
	}
	return p
}

func exists(t testing.TB, c client.Client, name string) bool {
	t.Helper()
	err := c.Get(context.Background(), client.ObjectKey{Namespace: retention.Namespace, Name: name}, &v1alpha1.SREProposal{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestT46_LoopProposalPassDeletesAClosedProposalAndKeepsAnOpenOne(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	closed := now.Add(-48 * time.Hour)
	c := proposalClient(t,
		sreProposal("closed", now.Add(-72*time.Hour), &closed),
		sreProposal("open", now.Add(-72*time.Hour), nil),
	)
	deleted := retention.NewDeletedCounter()
	loop := &retention.Loop{
		Proposals: &retention.Proposals{Client: c, Retention: 24 * time.Hour, Deleted: deleted, Now: func() time.Time { return now }},
		LastRun:   retention.NewLastRunGauge(),
		Now:       func() time.Time { return now },
	}

	if err := loop.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	if exists(t, c, "closed") || !exists(t, c, "open") {
		t.Fatalf("closed present=%v open present=%v", exists(t, c, "closed"), exists(t, c, "open"))
	}
	if got := testutil.ToFloat64(deleted.WithLabelValues(string(retention.ReasonExecuted))); got != 1 {
		t.Fatalf("deleted{Executed} = %v", got)
	}
}

func TestLoop_OnceRunsBothPassesAndRecordsTheCompletionTime(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	closed := now.Add(-48 * time.Hour)
	c := proposalClient(t, sreProposal("closed", now.Add(-72*time.Hour), &closed))
	src := &countingSource{items: []session.Summary{{ID: "ses_old", LastActivityAt: now.Add(-48 * time.Hour).Format(time.RFC3339Nano)}}}
	var gone []string
	gauge := retention.NewLastRunGauge()
	loop := &retention.Loop{
		Sessions: &retention.Sessions{
			Source: src, Days: 1, Now: func() time.Time { return now },
			Delete: func(_ context.Context, id string, _ func(session.Summary) bool) (bool, error) {
				gone = append(gone, id)
				return true, nil
			},
		},
		Proposals: &retention.Proposals{Client: c, Deleted: retention.NewDeletedCounter(), Now: func() time.Time { return now }},
		LastRun:   gauge, Now: func() time.Time { return now },
	}

	if got := testutil.ToFloat64(gauge); got != 0 {
		t.Fatalf("gauge before any pass = %v", got)
	}
	if err := loop.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(gone) != 1 || gone[0] != "ses_old" || exists(t, c, "closed") {
		t.Fatalf("sessions deleted %v, closed proposal present=%v", gone, exists(t, c, "closed"))
	}
	if got := testutil.ToFloat64(gauge); got != float64(now.Unix()) {
		t.Fatalf("gauge = %v, want %d", got, now.Unix())
	}
}

func TestLoop_AFailingPassLeavesTheTimestampStaleAndDoesNotStopTheOtherPass(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	closed := now.Add(-48 * time.Hour)
	c := proposalClient(t, sreProposal("closed", now.Add(-72*time.Hour), &closed))
	src := &countingSource{items: []session.Summary{{ID: "ses_old", LastActivityAt: now.Add(-48 * time.Hour).Format(time.RFC3339Nano)}}}
	boom := errors.New("backend down")
	gauge := retention.NewLastRunGauge()
	loop := &retention.Loop{
		Sessions: &retention.Sessions{
			Source: src, Days: 1, Now: func() time.Time { return now },
			Delete: func(context.Context, string, func(session.Summary) bool) (bool, error) { return false, boom },
		},
		Proposals: &retention.Proposals{Client: c, Deleted: retention.NewDeletedCounter(), Now: func() time.Time { return now }},
		LastRun:   gauge, Now: func() time.Time { return now },
	}

	if err := loop.Once(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if exists(t, c, "closed") {
		t.Fatal("the proposal pass did not run after the session pass failed")
	}
	if got := testutil.ToFloat64(gauge); got != 0 {
		t.Fatalf("gauge = %v after a failed pass", got)
	}
}

func TestLoop_RunPassesOnTheIntervalUntilTheContextEnds(t *testing.T) {
	src := &countingSource{}
	gauge := retention.NewLastRunGauge()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	loop := &retention.Loop{
		Sessions: &retention.Sessions{Source: src, Days: 1, Delete: func(context.Context, string, func(session.Summary) bool) (bool, error) { return true, nil }, Now: func() time.Time { return now }},
		Interval: 10 * time.Millisecond, LastRun: gauge, Now: func() time.Time { return now },
	}
	ctx, cancel := context.WithCancel(context.Background())
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		loop.Run(ctx)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for src.calls.Load() < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("only %d passes ran", src.calls.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := testutil.ToFloat64(gauge); got != float64(now.Unix()) {
		t.Fatalf("gauge = %v", got)
	}
	cancel()
	done.Wait()
	after := src.calls.Load()
	time.Sleep(60 * time.Millisecond)
	if src.calls.Load() != after {
		t.Fatal("a pass ran after Run returned")
	}
}

func TestLoop_RunWaitsForThePassInProgressBeforeReturning(t *testing.T) {
	src := &countingSource{items: []session.Summary{{ID: "ses_old", LastActivityAt: "2020-01-01T00:00:00Z"}}}
	started, release := make(chan struct{}), make(chan struct{})
	loop := &retention.Loop{
		Sessions: &retention.Sessions{Source: src, Days: 1, Delete: func(context.Context, string, func(session.Summary) bool) (bool, error) {
			close(started)
			<-release
			return true, nil
		}},
		Interval: time.Hour,
	}
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	go func() {
		loop.Run(ctx)
		close(returned)
	}()

	<-started
	cancel()
	select {
	case <-returned:
		t.Fatal("Run returned while a delete was in flight")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the pass finished")
	}
}
