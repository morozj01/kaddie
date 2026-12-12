// Package rebuild is the leader's takeover rebuild (Session Store §13): the
// work between winning the lease and going live. The caller keeps the process
// NotReady until Run returns, then starts the sweeper.
package rebuild

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
)

// ModeReader reads SREConfig/default live. Its error is not fatal: an
// unreadable object is Halted, which Restore then honours.
type ModeReader interface {
	Refresh(ctx context.Context) error
}

// NewSeconds returns kaddie_sessions_rebuild_seconds. The caller registers it.
func NewSeconds() prometheus.Histogram {
	return prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "kaddie_sessions_rebuild_seconds",
		Help:    "Time from winning the lease to being ready (Session Store §13).",
		Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 30, 60},
	})
}

// Deps are what a rebuild reads and restores.
type Deps struct {
	Mode      ModeReader
	Journal   *journal.Journal
	Scheduler *queue.Scheduler
	// Seconds, when set, observes the duration of a successful rebuild.
	Seconds prometheus.Histogram
	Log     *slog.Logger
}

// Run performs steps 2 to 5 of §13: a live read of SREConfig/default, the
// journal index with ListSummaries, and the scheduler restored from the
// sessions with a non-terminal run or a pending follow-up (which catches each
// of them up to its transcript tail and writes any owed follow-up through the
// normal append path). Step 1 and step 9 belong to the caller.
func Run(ctx context.Context, d Deps) error {
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	start := time.Now()
	if err := d.Mode.Refresh(ctx); err != nil {
		log.Warn("rebuild: SREConfig unreadable, treating as Halted", "error", err)
	}
	if err := d.Journal.Load(ctx); err != nil {
		return fmt.Errorf("rebuild: load index: %w", err)
	}
	if err := d.Scheduler.Restore(ctx); err != nil {
		return fmt.Errorf("rebuild: restore runs: %w", err)
	}
	took := time.Since(start)
	if d.Seconds != nil {
		d.Seconds.Observe(took.Seconds())
	}
	log.Info("rebuild complete", "durationMs", took.Milliseconds(), "sessions", len(d.Journal.Snapshot()))
	return nil
}
