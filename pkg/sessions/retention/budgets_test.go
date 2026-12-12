package retention_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
)

func TestHT10_ASessionWithFiftyCompletedRunsStillQueuesARunAndItsProposalsAreNotLimited(t *testing.T) {
	const runs, perRun = 50, 3
	w := newWorld(t, func(c *queue.Config) { c.MaxAttempts = 1 })
	ctx := context.Background()
	sid := w.start("run 1")

	for n := 1; n <= runs; n++ {
		if n > 1 {
			res, err := w.s.PostInput(ctx, sid, queue.Input{Source: session.SourceHuman, User: "ann", Text: fmt.Sprintf("run %d", n)})
			if err != nil || !res.RunQueued {
				t.Fatalf("message %d: %+v, %v", n, res, err)
			}
		}
		c := w.claim()
		if c == nil || c.SessionID != sid {
			t.Fatalf("run %d was not claimable: %+v", n, c)
		}
		drafts := make([]session.Draft, perRun)
		for i := range drafts {
			d, err := session.NewDraft("", "x", session.TypeProposalCreated, map[string]string{"name": fmt.Sprintf("prop-%d-%d", n, i)})
			if err != nil {
				t.Fatal(err)
			}
			drafts[i] = d
		}
		if _, err := w.s.Append(ctx, c.RunID, c.LeaseToken, 1, drafts); err != nil {
			t.Fatalf("run %d proposals: %v", n, err)
		}
		if err := w.s.EndRun(ctx, c.RunID, c.LeaseToken, queue.End{Outcome: session.OutcomeCompleted, Reason: "Done", Summary: "done"}); err != nil {
			t.Fatalf("end run %d: %v", n, err)
		}
	}

	var sum session.Summary
	for _, s := range w.j.Snapshot() {
		if s.ID == sid {
			sum = s
		}
	}
	if sum.LastRun == nil || sum.LastRun.Outcome != session.OutcomeCompleted || sum.CurrentRun != nil {
		t.Fatalf("state after %d runs: current=%+v last=%+v", runs, sum.CurrentRun, sum.LastRun)
	}
	if sum.Counts.Proposals != runs*perRun || len(sum.Proposals) != runs*perRun {
		t.Fatalf("proposals = %d (%d listed), want %d", sum.Counts.Proposals, len(sum.Proposals), runs*perRun)
	}

	res, err := w.s.PostInput(ctx, sid, queue.Input{Source: session.SourceHuman, User: "ann", Text: "one more"})
	if err != nil || !res.RunQueued {
		t.Fatalf("a session with %d completed runs refused a message: %+v, %v", runs, res, err)
	}
	if c := w.claim(); c == nil || c.SessionID != sid {
		t.Fatalf("the run after %d completed runs was not claimable: %+v", runs, c)
	}
}
