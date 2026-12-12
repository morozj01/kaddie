package server_test

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clienttesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/ha"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
)

const lastRunMetric = "kaddie_sessions_retention_last_run_timestamp_seconds"

func fastRetention(days int) func(*appOpts) {
	return func(o *appOpts) {
		o.config = func(c *server.AppConfig) {
			c.RetentionDays, c.RetentionInterval, c.ProposalRetention = days, 20*time.Millisecond, time.Hour
		}
	}
}

func withOpts(fs ...func(*appOpts)) func(*appOpts) {
	return func(o *appOpts) {
		for _, f := range fs {
			f(o)
		}
	}
}

func (a *appInstance) lastRun() float64 {
	a.t.Helper()
	res, err := http.Get(a.probeURL + "/metrics")
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	for line := range strings.SplitSeq(string(body), "\n") {
		if v, ok := strings.CutPrefix(line, lastRunMetric+" "); ok {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				a.t.Fatalf("metric value %q: %v", v, err)
			}
			return f
		}
	}
	a.t.Fatalf("/metrics lacks %s", lastRunMetric)
	return 0
}

func TestRetentionLoop_RunsOnlyWhileLeading(t *testing.T) {
	e := newEnv(t)
	leader := e.startApp(withOpts(fastRetention(0), func(o *appOpts) { o.elect, o.identity = true, ha.Identity("pod-a", "10.0.0.1") }))
	leader.waitReady()
	standby := e.startApp(withOpts(fastRetention(0), func(o *appOpts) { o.elect, o.identity = true, ha.Identity("pod-b", "10.0.0.2") }))
	standby.waitReady()

	want := float64(e.clock.Now().Unix())
	waitUntil(t, "the leader's retention pass", func() bool { return leader.lastRun() == want })
	time.Sleep(300 * time.Millisecond)
	if got := standby.lastRun(); got != 0 {
		t.Fatalf("a standby recorded a retention pass at %v", got)
	}
}

func TestRetentionLoop_RunsInHaltedAndDeletesAnExpiredSession(t *testing.T) {
	e := newEnv(t)
	a := e.startApp(fastRetention(1))
	a.waitReady()
	res, err := a.S.StartSession(context.Background(), queue.StartInput{Input: queue.Input{Source: session.SourceHuman, User: "ann", Text: "old"}})
	if err != nil {
		t.Fatal(err)
	}

	e.setMode(v1alpha1.ModeHalted)
	waitUntil(t, "the kill switch to be seen", func() bool {
		r, _ := a.claim("t-halted", 0)
		return r.Status != http.StatusNoContent && r.code(t) == "Halted"
	})
	e.clock.Advance(48 * time.Hour)
	want := float64(e.clock.Now().Unix())

	waitUntil(t, "a retention pass while Halted", func() bool { return a.lastRun() == want })
	for _, s := range a.J.Snapshot() {
		if s.ID == res.SessionID {
			t.Fatal("the expired session survived a retention pass in Halted")
		}
	}
}

func TestRetentionLoop_HandoverWaitsForThePassInProgressBeforeReleasingTheLease(t *testing.T) {
	e := newEnv(t)
	e.world()
	var released atomic.Bool
	e.kube.PrependReactor("update", "leases", func(act clienttesting.Action) (bool, runtime.Object, error) {
		if l, ok := act.(clienttesting.UpdateAction).GetObject().(*coordinationv1.Lease); ok && (l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity == "") {
			released.Store(true)
		}
		return false, nil, nil
	})
	var armed atomic.Bool
	inPass, unblock := make(chan struct{}, 1), make(chan struct{})
	a := e.startApp(withOpts(fastRetention(0), func(o *appOpts) {
		o.elect, o.identity = true, ha.Identity("pod-a", "10.0.0.1")
		o.wrapControl = func(c client.WithWatch) client.WithWatch {
			return interceptor.NewClient(c, interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*v1alpha1.SREProposalList); ok && armed.Load() {
					select {
					case inPass <- struct{}{}:
					default:
					}
					<-unblock
				}
				return c.List(ctx, list, opts...)
			}})
		}
	}))
	a.waitReady()

	armed.Store(true)
	select {
	case <-inPass:
	case <-time.After(10 * time.Second):
		t.Fatal("no retention pass started")
	}
	a.cancel()

	select {
	case <-a.finished:
		t.Fatal("the process stopped while a retention pass was running")
	case <-time.After(700 * time.Millisecond):
	}
	if released.Load() {
		t.Fatal("the lease was released while a retention pass was running")
	}

	close(unblock)
	if err := a.wait(); err != nil {
		t.Fatal(err)
	}
	if !released.Load() {
		t.Fatal("the lease was not released after the pass finished")
	}
	armed.Store(false)
}
