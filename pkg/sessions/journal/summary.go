package journal

import (
	"context"
	"encoding/json"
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
// with backoff.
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

// putOnce writes the entry's view if it is dirty.
func (j *Journal) putOnce(ctx context.Context, e *entry) error {
	e.putMu.Lock()
	defer e.putMu.Unlock()
	e.sumMu.Lock()
	if e.deleted || !e.dirty || !e.viewOK {
		e.dirty = false
		e.sumMu.Unlock()
		return nil
	}
	doc, err := json.Marshal(e.view)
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
	}
	return err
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
