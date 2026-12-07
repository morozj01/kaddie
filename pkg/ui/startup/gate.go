// Package startup is the self-check of ui §4.5: a table of named checks that
// gates /readyz. Until every check has passed once the pod stays unready and
// each failure logs one line naming the check and what the installer must
// change. After that the gate stays open.
package startup

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

const (
	// CheckTimeout bounds one startup check; the readiness probe's timeout
	// must exceed it.
	CheckTimeout           = 10 * time.Second
	unchangedRelogInterval = time.Minute
)

// Check is one startup check.
type Check struct {
	// Name is the stable name logged and tested.
	Name string
	// Fix tells the installer what to change when the check fails.
	Fix string
	// Run returns nil when the check passes. Its error is logged and must hold
	// no secret.
	Run func(ctx context.Context) error
}

// Gate runs the checks for /readyz. It implements server.Readiness.
type Gate struct {
	log *slog.Logger
	now func() time.Time

	mu     sync.Mutex
	checks []Check
	open   bool
	logged map[string]logged
}

type logged struct {
	problem string
	at      time.Time
}

func NewGate(log *slog.Logger) *Gate {
	return &Gate{log: log, now: time.Now, logged: map[string]logged{}}
}

// Add registers checks. It must be called before the server takes traffic.
func (g *Gate) Add(checks ...Check) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checks = append(g.checks, checks...)
}

// Ready runs every check until all have passed once, then returns nil forever.
// A failure is logged, one line per failed check. The checks outlive a probe
// that gives up: each is bounded by CheckTimeout, not by the probe's deadline.
func (g *Gate) Ready(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	g.mu.Lock()
	if g.open {
		g.mu.Unlock()
		return nil
	}
	checks := append([]Check(nil), g.checks...)
	g.mu.Unlock()

	errs := make([]error, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, CheckTimeout)
			defer cancel()
			errs[i] = c.Run(cctx)
		}()
	}
	wg.Wait()

	var failed []error
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, c := range checks {
		if errs[i] == nil {
			delete(g.logged, c.Name)
			continue
		}
		failed = append(failed, errors.New(c.Name))
		g.logFailure(c, errs[i])
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	g.open = true
	g.log.Info("startup checks passed", "checks", len(checks))
	return nil
}

func (g *Gate) logFailure(c Check, err error) {
	now := g.now()
	prev, seen := g.logged[c.Name]
	if seen && prev.problem == err.Error() && now.Sub(prev.at) < unchangedRelogInterval {
		return
	}
	g.logged[c.Name] = logged{problem: err.Error(), at: now}
	g.log.Error("startup check failed", "check", c.Name, "problem", err.Error(), "fix", c.Fix)
}
