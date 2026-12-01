// Package ha is leader election for kaddie-sessions (Session Store §3). One
// replica holds the Lease and does all leader work. client-go's election is
// not fencing (the journal's expectedSeq is), so losing the lease stops the
// process rather than trying to carry on. The caller emits the leader.acquired
// and leader.lost audit events from the hooks.
package ha

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

// Namespace holds the Lease.
const Namespace = "kaddie-system"

// Identity is the holderIdentity a pod writes: <POD_NAME>_<POD_IP>.
func Identity(podName, podIP string) string { return podName + "_" + podIP }

// Hooks are what the process does at each change of leadership. Each is
// optional.
type Hooks struct {
	// LeaseObserved is called when the Lease has been read at least once, which
	// is all a standby needs to be Ready.
	LeaseObserved func()
	// Acquired starts the leader work. It is called in its own goroutine; ctx
	// ends when leadership ends for any reason, including a graceful stop.
	Acquired func(ctx context.Context)
	// Lost is called when leadership ends while the process still wanted it:
	// renewal failed past RenewDeadline. The caller stops leader work and
	// exits non-zero. It is not called after a cancelled Run.
	Lost func()
}

// Runner holds an election until ctx ends.
type Runner interface {
	Run(ctx context.Context, h Hooks) error
}

// Config configures an Elector.
type Config struct {
	Client        kubernetes.Interface
	LeaseName     string
	Identity      string
	LeaseDuration time.Duration
	RenewDeadline time.Duration
	RetryPeriod   time.Duration
	Metrics       *Metrics
	Log           *slog.Logger
}

// Elector runs client-go's leader election on the Lease LeaseName in
// kaddie-system with ReleaseOnCancel.
type Elector struct{ cfg Config }

func NewElector(cfg Config) *Elector {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Elector{cfg: cfg}
}

// Run blocks until the election ends. When ctx is cancelled the Lease is
// released before Run returns, so the caller cancels ctx only after all work
// guarded by the lease has finished (§3.6 step 5). Run returns an error only
// for an invalid configuration.
func (e *Elector) Run(ctx context.Context, h Hooks) error {
	c := e.cfg
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Name: c.LeaseName, Namespace: Namespace},
			Client:     c.Client.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{Identity: c.Identity},
		},
		LeaseDuration:   c.LeaseDuration,
		RenewDeadline:   c.RenewDeadline,
		RetryPeriod:     c.RetryPeriod,
		ReleaseOnCancel: true,
		Name:            c.LeaseName,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(lctx context.Context) {
				c.Metrics.leader(true)
				if h.Acquired != nil {
					h.Acquired(lctx)
				}
			},
			OnStoppedLeading: func() {
				c.Metrics.leader(false)
				if ctx.Err() != nil {
					return
				}
				if h.Lost != nil {
					h.Lost()
				}
			},
			OnNewLeader: func(holder string) {
				c.Metrics.transition()
				c.Log.Info("leader observed", "holder", holder, "identity", c.Identity)
				if h.LeaseObserved != nil {
					h.LeaseObserved()
				}
			},
		},
	})
	if err != nil {
		return fmt.Errorf("ha: leader election: %w", err)
	}
	le.Run(ctx)
	return nil
}

// Static is the election of a process started without --leader-elect: it
// leads unconditionally. Tests use it to put several instances on one store.
type Static struct{ Metrics *Metrics }

func (s Static) Run(ctx context.Context, h Hooks) error {
	if h.LeaseObserved != nil {
		h.LeaseObserved()
	}
	s.Metrics.leader(true)
	if h.Acquired != nil {
		go h.Acquired(ctx)
	}
	<-ctx.Done()
	s.Metrics.leader(false)
	return nil
}
