package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

const maxSummaryBackoff = 5 * time.Second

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

func (j *Journal) storeOwedSummary(ctx context.Context, e *entry) error {
	e.sumMu.Lock()
	need := e.owed > e.stored
	e.sumMu.Unlock()
	if !need {
		return nil
	}
	if err := j.putOwedSummary(context.WithoutCancel(ctx), e); err != nil {
		e.sumMu.Lock()
		e.dirty = true
		e.sumMu.Unlock()
		return fmt.Errorf("%w: summary: %w", ErrStoreUnavailable, err)
	}
	return nil
}

func (j *Journal) putOnce(ctx context.Context, e *entry) error {
	return j.putDirtySummary(ctx, e)
}

func (j *Journal) putOwedSummary(ctx context.Context, e *entry) error {
	return j.putSummary(ctx, e, func() bool {
		if e.owed <= e.stored {
			return false
		}
		if e.deleted || !e.viewOK {
			e.dirty = false
			return false
		}
		return true
	})
}

func (j *Journal) putDirtySummary(ctx context.Context, e *entry) error {
	return j.putSummary(ctx, e, func() bool {
		if e.deleted || !e.dirty || !e.viewOK {
			e.dirty = false
			return false
		}
		return true
	})
}

// putSummary writes e's summary when due reports it should, which it decides holding e.sumMu.
func (j *Journal) putSummary(ctx context.Context, e *entry, due func() bool) error {
	e.putMu.Lock()
	defer e.putMu.Unlock()
	if j.fenced.Load() {
		return ErrLostLeadership
	}
	e.sumMu.Lock()
	if !due() {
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
