package queue

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
)

const tokenBytes = 32

func newToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("queue: lease token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// hashToken is the form of a lease token that memory and run_claimed keep.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Claim hands the oldest eligible Queued run to an agent (§10.3), waiting up
// to wait (capped at ClaimMaxWait) for one. A nil Claim with a nil error is
// the 204. A retry with the same agentThreadID returns the same claim while
// its lease is held.
func (s *Scheduler) Claim(ctx context.Context, agentThreadID string, wait time.Duration) (*Claim, error) {
	var fl *flight
	if agentThreadID != "" {
		s.mu.Lock()
		if c := s.heldClaimLocked(agentThreadID); c != nil {
			s.mu.Unlock()
			return c, nil
		}
		if f := s.flights[agentThreadID]; f != nil {
			s.mu.Unlock()
			select {
			case <-f.done:
				return f.claim, f.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		fl = &flight{done: make(chan struct{})}
		s.flights[agentThreadID] = fl
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			delete(s.flights, agentThreadID)
			s.mu.Unlock()
			close(fl.done)
		}()
	}
	c, err := s.claim(ctx, agentThreadID, wait)
	if fl != nil {
		fl.claim, fl.err = c, err
	}
	return c, err
}

func (s *Scheduler) heldClaimLocked(threadID string) *Claim {
	m, ok := s.claims[threadID]
	if !ok {
		return nil
	}
	r := s.runs[m.claim.RunID]
	if r == nil || !r.held() || r.fenced || r.leaseHash != hashToken(m.claim.LeaseToken) || s.cfg.Now().After(m.expires) {
		delete(s.claims, threadID)
		return nil
	}
	c := m.claim
	c.LeaseExpiresAt = r.leaseExpiry
	return &c
}

func (s *Scheduler) claim(ctx context.Context, threadID string, wait time.Duration) (*Claim, error) {
	started := time.Now()
	deadline := time.NewTimer(max(0, min(wait, s.cfg.ClaimMaxWait)))
	defer deadline.Stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if s.halted(ctx) {
			return nil, ErrHalted
		}
		var r *run
		ch := make(chan struct{}, 1)
		s.mu.Lock()
		if s.active < s.cfg.MaxConcurrentRuns && len(s.queue) > 0 {
			r = s.queue[0]
			s.queue = s.queue[1:]
			r.reserved = true
			s.active++
			s.wakeLocked()
		}
		s.waiters[ch] = struct{}{}
		s.mu.Unlock()

		if r != nil {
			s.removeWaiter(ch)
			c, retry, err := s.claimRun(ctx, r, threadID)
			if err != nil {
				return nil, err
			}
			if !retry {
				s.cfg.Metrics.claimWait(time.Since(started))
				return c, nil
			}
			continue
		}
		select {
		case <-ch:
		case <-tick.C:
		case <-deadline.C:
			s.removeWaiter(ch)
			return nil, nil
		case <-ctx.Done():
			s.removeWaiter(ch)
			return nil, ctx.Err()
		}
		s.removeWaiter(ch)
	}
}

func (s *Scheduler) removeWaiter(ch chan struct{}) {
	s.mu.Lock()
	delete(s.waiters, ch)
	s.mu.Unlock()
}

// claimRun appends run_claimed for a run the caller has reserved. retry is
// true when the session's records show the run is no longer Queued, so the
// caller should pick again.
func (s *Scheduler) claimRun(ctx context.Context, r *run, threadID string) (c *Claim, retry bool, err error) {
	token, err := newToken()
	if err != nil {
		s.unreserve(r)
		return nil, false, err
	}
	hash := hashToken(token)
	done := false
	err = s.j.Do(ctx, r.session, journal.MustExist, func(tx *journal.Tx) error {
		sum := tx.Summary()
		cur := sum.CurrentRun
		if cur == nil || cur.ID != r.id || cur.State != session.RunStateQueued {
			s.mu.Lock()
			r.reserved = false
			s.active--
			s.reconcileLocked(sum)
			s.wakeLocked()
			s.mu.Unlock()
			retry = true
			return nil
		}
		tr, err := Next(session.RunStateQueued, EventClaim, Facts{})
		if err != nil {
			return err
		}
		d, err := session.NewDraft(r.id, actorSessions, tr.Record, session.RunClaimed{
			Attempt: cur.Attempt, LeaseSeconds: s.cfg.LeaseSeconds, LeaseTokenHash: hash,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(ctx, "", d); err != nil {
			return err
		}
		s.mu.Lock()
		now := s.cfg.Now()
		r.reserved, r.fenced, r.overlaid = false, false, false
		r.state = tr.To
		r.attempt = cur.Attempt
		r.leaseHash = hash
		r.leaseExpiry = now.Add(time.Duration(s.cfg.LeaseSeconds) * time.Second)
		r.batchKnown, r.lastBatch, r.lastResult = true, 0, journal.Result{}
		c = &Claim{
			RunID: r.id, SessionID: r.session, Attempt: r.attempt, LeaseToken: token,
			LeaseSeconds: s.cfg.LeaseSeconds, LeaseExpiresAt: r.leaseExpiry,
			SessionSource: sum.Source, QueuedBy: cur.QueuedBy,
		}
		if threadID != "" {
			s.claims[threadID] = claimMemo{claim: *c, expires: now.Add(s.cfg.DedupeWindow)}
		}
		s.wakeLocked()
		s.mu.Unlock()
		done = true
		return nil
	})
	if err != nil && !done {
		s.mu.Lock()
		if s.runs[r.id] == r && r.reserved {
			if errors.Is(err, journal.ErrNotFound) {
				s.dropLocked(r)
			} else {
				r.reserved = false
				s.active--
				s.enqueueLocked(r)
			}
			s.wakeLocked()
		}
		s.mu.Unlock()
		return nil, false, err
	}
	if retry {
		return nil, true, nil
	}
	return c, false, nil
}

func (s *Scheduler) unreserve(r *run) {
	s.mu.Lock()
	if s.runs[r.id] == r && r.reserved {
		r.reserved = false
		s.active--
		s.enqueueLocked(r)
		s.wakeLocked()
	}
	s.mu.Unlock()
}
