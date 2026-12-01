package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/morozj01/kaddie/pkg/sessionstore"
)

const maxSummaryBackoff = 5 * time.Second

// publishLocked copies the summary into the entry's read view and, when
// flush is set, queues a PutSummary (§11.2). The session mutex is held, or
// the entry is not yet shared.
func (e *entry) publishLocked(j *Journal, flush bool) {
	e.sumMu.Lock()
	e.view = cloneSummary(e.sum)
	e.viewOK = true
	e.ver++
	start := false
	if flush {
		e.dirty = true
		if !e.flushing {
			e.flushing = true
			start = true
		}
	}
	delay := time.Until(e.lastPut.Add(j.cfg.SummaryInterval))
	e.sumMu.Unlock()
	if start && !j.startFlush(e, delay) {
		e.sumMu.Lock()
		e.flushing = false
		e.sumMu.Unlock()
	}
}

// flushLoop keeps at most one PutSummary in flight per entry and at most one
// per SummaryInterval, always writing the latest view, and retries failures
// with backoff until the journal is fenced.
func (j *Journal) flushLoop(e *entry, delay time.Duration) {
	var backoff time.Duration
	for {
		if delay > 0 {
			t := time.NewTimer(delay)
			select {
			case <-t.C:
			case <-j.done:
				t.Stop()
				e.sumMu.Lock()
				e.flushing = false
				e.sumMu.Unlock()
				return
			}
		}
		err := j.putOnce(context.Background(), e)
		e.sumMu.Lock()
		e.lastPut = time.Now()
		switch {
		case errors.Is(err, ErrLostLeadership):
			e.flushing = false
			e.sumMu.Unlock()
			return
		case err != nil:
			e.dirty = true
			backoff = min(max(backoff*2, j.cfg.SummaryInterval), maxSummaryBackoff)
			delay = backoff
		case !e.dirty:
			e.flushing = false
			e.sumMu.Unlock()
			return
		default:
			backoff = 0
			delay = j.cfg.SummaryInterval
		}
		e.sumMu.Unlock()
	}
}

// storeOwedSummary makes the summary owed by a commit in this Do durable
// before Do returns: that of a session created, so an acknowledged session is
// listed after a restart, and that of a session a rebuild must now restore,
// so an acknowledged run or follow-up is not lost with a coalesced write.
// Other summary writes stay coalesced; the tail catches up a lagging summary.
// The session mutex is held.
func (j *Journal) storeOwedSummary(ctx context.Context, e *entry) error {
	e.sumMu.Lock()
	need := e.owed > e.stored
	e.sumMu.Unlock()
	if !need {
		return nil
	}
	if err := j.putSummary(context.WithoutCancel(ctx), e, true); err != nil {
		e.sumMu.Lock()
		e.dirty = true
		e.sumMu.Unlock()
		return fmt.Errorf("%w: summary: %w", ErrStoreUnavailable, err)
	}
	return nil
}

// putOnce writes the entry's view if it is dirty.
func (j *Journal) putOnce(ctx context.Context, e *entry) error {
	return j.putSummary(ctx, e, false)
}

// putSummary writes the entry's view. Unless force is set it does nothing
// when the view is clean. force writes while the owed version is not stored,
// even after an in-flight write took the dirty flag and failed.
func (j *Journal) putSummary(ctx context.Context, e *entry, force bool) error {
	e.putMu.Lock()
	defer e.putMu.Unlock()
	if j.fenced.Load() {
		return ErrLostLeadership
	}
	e.sumMu.Lock()
	if force && e.owed <= e.stored {
		e.sumMu.Unlock()
		return nil
	}
	if e.deleted || (!e.dirty && !force) || !e.viewOK {
		e.dirty = false
		e.sumMu.Unlock()
		return nil
	}
	doc, err := json.Marshal(e.view)
	ver := e.ver
	e.dirty = false
	e.sumMu.Unlock()
	if err != nil {
		return err
	}
	err = j.timed("put_summary", func() error {
		c, cancel := context.WithTimeout(ctx, storeTimeout)
		defer cancel()
		return j.store.PutSummary(c, sessionstore.SessionID(e.id), doc)
	})
	if err != nil {
		j.log.Warn("journal: summary write failed, will retry", "session", e.id, "error", err)
		return err
	}
	e.sumMu.Lock()
	e.stored = max(e.stored, ver)
	e.sumMu.Unlock()
	return nil
}

// Flush writes every pending summary now and waits for writes in flight. Use it at shutdown and in tests.
func (j *Journal) Flush(ctx context.Context) error {
	j.mu.Lock()
	es := make([]*entry, 0, len(j.entries))
	for _, e := range j.entries {
		es = append(es, e)
	}
	j.mu.Unlock()
	for _, e := range es {
		if err := j.putOnce(ctx, e); err != nil {
			e.sumMu.Lock()
			e.dirty = true
			e.sumMu.Unlock()
			return fmt.Errorf("%w: flush: %w", ErrStoreUnavailable, err)
		}
	}
	return nil
}
