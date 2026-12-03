package server

import (
	"context"
	"sync"
	"sync/atomic"
)

// Phase is where this process stands in Session Store §3.6 and §13.
type Phase int32

const (
	// PhaseStandby: not the leader. Every API request is NotLeader.
	PhaseStandby Phase = iota
	// PhaseRebuilding: won the lease, restoring state. Every API request is NotReady.
	PhaseRebuilding
	// PhaseServing: leading and ready.
	PhaseServing
	// PhaseDraining: handing over. Pending claims end empty, writes are
	// NotLeader, reads continue.
	PhaseDraining
	// PhaseStopped: leadership lost or fenced. Every API request is NotLeader.
	PhaseStopped
)

func (p Phase) String() string {
	return [...]string{"Standby", "Rebuilding", "Serving", "Draining", "Stopped"}[p]
}

// Lifecycle is the phase of the process, shared by the API gate, the probes
// and whatever drives the phases (the app, or a test).
type Lifecycle struct {
	phase         atomic.Int32
	shuttingDown  atomic.Bool
	leaseObserved atomic.Bool

	mu    sync.Mutex
	drain chan struct{}
}

func NewLifecycle(initial Phase) *Lifecycle {
	l := &Lifecycle{drain: make(chan struct{})}
	l.Set(initial)
	return l
}

func (l *Lifecycle) Phase() Phase { return Phase(l.phase.Load()) }

// Set moves to p. Entering PhaseDraining or PhaseStopped releases every
// context handed out by DrainContext.
func (l *Lifecycle) Set(p Phase) {
	l.phase.Store(int32(p))
	if p == PhaseDraining || p == PhaseStopped {
		l.mu.Lock()
		select {
		case <-l.drain:
		default:
			close(l.drain)
		}
		l.mu.Unlock()
	}
}

// SetShuttingDown makes /readyz fail while the API keeps serving (§3.6 step 1).
func (l *Lifecycle) SetShuttingDown() { l.shuttingDown.Store(true) }

// SetLeaseObserved records that the Lease has been seen at least once, which
// is all a standby needs to be Ready (§3.4).
func (l *Lifecycle) SetLeaseObserved() { l.leaseObserved.Store(true) }

// Draining reports whether pending claims should end.
func (l *Lifecycle) Draining() bool {
	select {
	case <-l.drain:
		return true
	default:
		return false
	}
}

// DrainContext returns ctx cancelled when the process starts to drain.
func (l *Lifecycle) DrainContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-l.drain:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}
