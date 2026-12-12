package ha_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/kaddieorg/kaddie/pkg/sessions/ha"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func elector(c *fake.Clientset, id string, m *ha.Metrics) *ha.Elector {
	return ha.NewElector(ha.Config{
		Client: c, LeaseName: "kaddie-sessions-leader", Identity: id,
		LeaseDuration: 3 * time.Second, RenewDeadline: 2 * time.Second, RetryPeriod: 200 * time.Millisecond,
		Metrics: m, Log: discard,
	})
}

func holder(t *testing.T, c *fake.Clientset) string {
	t.Helper()
	l, err := c.CoordinationV1().Leases(ha.Namespace).Get(context.Background(), "kaddie-sessions-leader", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get lease: %v", err)
	}
	if l.Spec.HolderIdentity == nil {
		return ""
	}
	return *l.Spec.HolderIdentity
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestIdentity_IsPodNameUnderscorePodIP(t *testing.T) {
	if got := ha.Identity("kaddie-sessions-0", "10.0.0.7"); got != "kaddie-sessions-0_10.0.0.7" {
		t.Fatal(got)
	}
}

func TestElector_AcquiresTheNamedLeaseAndReportsIt(t *testing.T) {
	c := fake.NewClientset()
	m := ha.NewMetrics()
	ctx, cancel := context.WithCancel(context.Background())
	var acquired, observed atomic.Bool
	done := make(chan error, 1)
	go func() {
		done <- elector(c, ha.Identity("pod-a", "10.0.0.1"), m).Run(ctx, ha.Hooks{
			Acquired:      func(context.Context) { acquired.Store(true) },
			LeaseObserved: func() { observed.Store(true) },
		})
	}()
	waitFor(t, "leadership", acquired.Load)
	if !observed.Load() || holder(t, c) != "pod-a_10.0.0.1" {
		t.Fatalf("observed=%v holder=%q", observed.Load(), holder(t, c))
	}
	if testutil.ToFloat64(m.Leader) != 1 || testutil.ToFloat64(m.Transitions) < 1 {
		t.Fatal("kaddie_sessions_leader and _leader_transitions_total were not set")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if testutil.ToFloat64(m.Leader) != 0 {
		t.Fatal("kaddie_sessions_leader must drop to 0 when leadership ends")
	}
}

func TestElector_CancelReleasesTheLeaseSoAStandbyTakesOverWithoutWaitingForExpiry(t *testing.T) {
	c := fake.NewClientset()
	ctxA, cancelA := context.WithCancel(context.Background())
	var aLed atomic.Bool
	doneA := make(chan error, 1)
	go func() {
		doneA <- elector(c, "a", nil).Run(ctxA, ha.Hooks{Acquired: func(context.Context) { aLed.Store(true) }})
	}()
	waitFor(t, "a to lead", aLed.Load)

	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	var bLed atomic.Bool
	go func() {
		_ = elector(c, "b", nil).Run(ctxB, ha.Hooks{Acquired: func(context.Context) { bLed.Store(true) }})
	}()
	time.Sleep(500 * time.Millisecond)
	if bLed.Load() {
		t.Fatal("a standby led while the leader held the lease")
	}

	released := time.Now()
	cancelA()
	if err := <-doneA; err != nil {
		t.Fatal(err)
	}
	waitFor(t, "b to lead", bLed.Load)
	if took := time.Since(released); took >= 3*time.Second {
		t.Fatalf("takeover took %v, as long as the lease duration: the lease was not released", took)
	}
	if holder(t, c) != "b" {
		t.Fatalf("holder %q", holder(t, c))
	}
}

func TestElector_FailedRenewalCancelsLeaderWorkAndCallsLost(t *testing.T) {
	c := fake.NewClientset()
	var failing atomic.Bool
	c.PrependReactor("update", "leases", func(clienttesting.Action) (bool, runtime.Object, error) {
		if failing.Load() {
			return true, nil, errors.New("apiserver unreachable")
		}
		return false, nil, nil
	})
	var lost atomic.Int32
	var work atomic.Value
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- elector(c, "a", nil).Run(ctx, ha.Hooks{
			Acquired: func(lctx context.Context) { work.Store(lctx) },
			Lost:     func() { lost.Add(1) },
		})
	}()
	waitFor(t, "leadership", func() bool { return work.Load() != nil })

	failing.Store(true)
	waitFor(t, "Lost", func() bool { return lost.Load() == 1 })
	if work.Load().(context.Context).Err() == nil {
		t.Fatal("the leader work context must end when leadership is lost")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after leadership was lost")
	}
	if lost.Load() != 1 {
		t.Fatalf("Lost called %d times", lost.Load())
	}
}

func TestElector_CancelledRunDoesNotReportLost(t *testing.T) {
	c := fake.NewClientset()
	var lost atomic.Int32
	var led atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- elector(c, "a", nil).Run(ctx, ha.Hooks{Acquired: func(context.Context) { led.Store(true) }, Lost: func() { lost.Add(1) }})
	}()
	waitFor(t, "leadership", led.Load)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if lost.Load() != 0 {
		t.Fatal("a graceful stop is not a loss")
	}
}

func TestElector_RejectsTimingsClientGoWouldRefuse(t *testing.T) {
	c := fake.NewClientset()
	e := ha.NewElector(ha.Config{Client: c, LeaseName: "l", Identity: "a", LeaseDuration: 10 * time.Second, RenewDeadline: 10 * time.Second, RetryPeriod: time.Second})
	if err := e.Run(context.Background(), ha.Hooks{}); err == nil {
		t.Fatal("renewDeadline == leaseDuration must be refused")
	}
}

func TestStatic_LeadsAtOnceAndStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	led := make(chan struct{})
	done := make(chan error, 1)
	m := ha.NewMetrics()
	go func() {
		done <- ha.Static{Metrics: m}.Run(ctx, ha.Hooks{Acquired: func(context.Context) { close(led) }})
	}()
	select {
	case <-led:
	case <-time.After(time.Second):
		t.Fatal("did not lead")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
