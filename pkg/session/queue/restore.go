package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
)

// Restore rebuilds the scheduler from the journal's summaries (§13 steps
// 4-6). It runs once, after journal.Load, before the leader serves.
func (s *Scheduler) Restore(ctx context.Context) error {
	halted := s.halted(ctx)
	today := s.cfg.Now().UTC().Format(dayLayout)
	var ids []string
	trig := 0
	for _, sum := range s.j.Snapshot() {
		if sum.CurrentRun != nil || sum.FollowUpPending {
			ids = append(ids, sum.ID)
			continue
		}
		trig += sum.Counts.TriggerRunsByDay[today]
	}
	s.mu.Lock()
	s.trigDay, s.trigCount = today, trig
	s.mu.Unlock()

	for _, id := range ids {
		err := s.j.Do(ctx, id, journal.MustExist, func(tx *journal.Tx) error {
			return s.restoreSession(ctx, tx, halted, today)
		})
		if err != nil && !errors.Is(err, journal.ErrNotFound) {
			return fmt.Errorf("queue: restore session %s: %w", id, err)
		}
	}
	s.Wake()
	return nil
}

func (s *Scheduler) restoreSession(ctx context.Context, tx *journal.Tx, halted bool, today string) error {
	sum := tx.Summary()
	cur := sum.CurrentRun
	s.mu.Lock()
	s.trigCount += sum.Counts.TriggerRunsByDay[today]
	s.mu.Unlock()

	switch {
	case cur == nil:
		if !sum.FollowUpPending || halted {
			return nil
		}
		by := session.QueuedByTrigger
		if sum.Source == session.SourceHuman {
			by = session.QueuedByHuman
		}
		d, err := queuedDraft(s.cfg.NewID("run"), session.RunQueued{
			Attempt: 1, QueuedBy: by, Reason: session.ReasonFollowUp, InputThroughSeq: sum.LastInputSeq,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(ctx, "", d); err != nil {
			return err
		}
		s.mu.Lock()
		s.reconcileLocked(tx.Summary())
		if by == session.QueuedByTrigger {
			s.trigCount++
		}
		s.mu.Unlock()

	case halted:
		drafts, _, err := endDrafts(sum, cur.ID, actorSessions,
			session.RunEnded{Outcome: session.OutcomeAborted, Reason: session.ReasonHalted, Attempt: cur.Attempt}, true, "", "")
		if err != nil {
			return err
		}
		if _, err := tx.Append(ctx, "", drafts...); err != nil {
			return err
		}
		s.mu.Lock()
		s.reconcileLocked(tx.Summary())
		s.cfg.Metrics.run(session.OutcomeAborted, session.ReasonHalted)
		s.mu.Unlock()

	case cur.State == session.RunStateQueued:
		s.mu.Lock()
		s.reconcileLocked(sum)
		s.mu.Unlock()

	default:
		hash, human, err := findLease(ctx, tx, cur)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.reconcileLocked(sum)
		if r := s.bySession[sum.ID]; r != nil {
			r.leaseHash, r.humanInput = hash, human
		}
		s.mu.Unlock()
	}
	return nil
}

// findLease reads the current attempt's run_claimed for its token hash, and
// whether a human message arrived after the run was first claimed. Without a
// hash no token matches and the lease simply runs out.
func findLease(ctx context.Context, tx *journal.Tx, cur *session.CurrentRun) (hash string, human bool, err error) {
	err = tx.ReadFrom(ctx, cur.FirstClaimSeq, func(r session.Record) bool {
		switch {
		case r.Type == session.TypeRunClaimed && r.Run == cur.ID:
			var d session.RunClaimed
			if json.Unmarshal(r.Data, &d) == nil && d.Attempt == cur.Attempt {
				hash = d.LeaseTokenHash
			}
		case r.Type == session.TypeMessage && r.Seq > cur.FirstClaimSeq && strings.HasPrefix(r.Actor, "human:"):
			human = true
		}
		return true
	})
	if errors.Is(err, session.ErrIntegrity) {
		return "", human, nil
	}
	return hash, human, err
}
