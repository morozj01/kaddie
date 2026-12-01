package queue_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/session/queue"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
	"github.com/morozj01/kaddie/pkg/sessions/journal/journaltest"
)

// restart simulates a new process on the same store directory: pending
// summaries are flushed, as a clean shutdown would, then a fresh journal and
// scheduler load and restore from the store.
func (e *env) restart() *env {
	e.t.Helper()
	if err := e.j.Flush(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	e.j.Close()
	n := *e
	n.conflicts = &atomic.Int32{}
	n.build(journaltest.OpenFS(e.t, e.dir))
	return &n
}

// crash is restart without the clean shutdown: pending summaries are lost.
func (e *env) crash() *env {
	e.t.Helper()
	e.j.Close()
	n := *e
	n.conflicts = &atomic.Int32{}
	n.build(journaltest.OpenFS(e.t, e.dir))
	return &n
}

func (e *env) restore() {
	e.t.Helper()
	ctx := context.Background()
	if err := e.j.Load(ctx); err != nil {
		e.t.Fatal(err)
	}
	if err := e.s.Restore(ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) endWithoutFollowUp(sid string, c *queue.Claim) {
	e.t.Helper()
	ctx := context.Background()
	err := e.j.Do(ctx, sid, journal.MustExist, func(tx *journal.Tx) error {
		d, err := session.NewDraft(c.RunID, "kaddie-agent", session.TypeRunEnded, session.RunEnded{Outcome: session.OutcomeCompleted, Reason: "Done", Attempt: 1})
		if err != nil {
			return err
		}
		_, err = tx.Append(ctx, "", d)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestRestore_RebuildsTheQueueLeasesAndOwedFollowUps(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = 10 })
	ctx := context.Background()

	s3 := e.start("claimed")
	e.clock.Advance(time.Second)
	s4 := e.start("owed")
	e.clock.Advance(time.Second)
	s1 := e.start("queued one")
	e.clock.Advance(time.Second)
	s2 := e.start("queued two")

	c3 := e.mustClaim()
	c4 := e.mustClaim()
	if c3.SessionID != s3.SessionID || c4.SessionID != s4.SessionID {
		t.Fatal("unexpected claim order")
	}
	e.heartbeat(c3)
	e.post(s3.SessionID, "arrived while claimed")
	e.post(s4.SessionID, "arrived while claimed")
	e.endWithoutFollowUp(s4.SessionID, c4)
	if s := e.summary(s4.SessionID); s.CurrentRun != nil || !s.FollowUpPending {
		t.Fatalf("setup: %+v", s)
	}
	e.clock.Advance(59 * time.Second)

	r := e.restart()
	r.restore()

	for i, want := range []string{s1.RunID, s2.RunID} {
		if got := r.mustClaim(); got.RunID != want {
			t.Fatalf("restored queue position %d: %s, want %s", i, got.RunID, want)
		}
	}
	followUp := r.mustClaim()
	if followUp.SessionID != s4.SessionID || followUp.RunID == c4.RunID || followUp.Attempt != 1 {
		t.Fatalf("owed follow-up: %+v", followUp)
	}
	q := decode[session.RunQueued](t, r.ofType(s4.SessionID, session.TypeRunQueued)[1])
	if q.Reason != session.ReasonFollowUp || q.InputThroughSeq != r.summary(s4.SessionID).LastInputSeq {
		t.Fatalf("follow-up record %+v", q)
	}
	if r.claim() != nil {
		t.Fatal("extra run")
	}

	if _, err := r.s.Heartbeat(ctx, c3.RunID, c3.LeaseToken); err != nil {
		t.Fatalf("the old agent token after a restart: %v", err)
	}
	if _, err := r.s.Append(ctx, c3.RunID, c3.LeaseToken, 7, []session.Draft{agentDraft("llm_turn", 1)}); err != nil {
		t.Fatalf("append continuing the agent batchSeq after a restart: %v", err)
	}
	if _, err := r.s.Append(ctx, c3.RunID, c3.LeaseToken, 9, []session.Draft{agentDraft("llm_turn", 2)}); !errors.Is(err, queue.ErrInvalidArgument) {
		t.Fatalf("batch gap after the first: %v", err)
	}
	if n := len(r.ofType(s3.SessionID, session.TypeRunQueued)); n != 1 {
		t.Fatalf("a restart consumed an attempt: %d run_queued", n)
	}
	if got := r.summary(s3.SessionID).CurrentRun; got.Attempt != 1 || got.ID != s3.RunID {
		t.Fatalf("current run %+v", got)
	}

	if err := r.end(c3, session.OutcomeCompleted, "Done"); err != nil {
		t.Fatalf("EndRun with the old token: %v", err)
	}
	if recs := r.ofType(s3.SessionID, session.TypeRunQueued); len(recs) != 2 || decode[session.RunQueued](t, recs[1]).Reason != session.ReasonFollowUp {
		t.Fatalf("the owed follow-up of the restored run was lost: %d", len(recs))
	}
}

func TestRestore_ARestoredLeaseGetsAFreshWindowAndThenExpiresNormally(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.start("x")
	c := e.mustClaim()
	e.heartbeat(c)
	e.clock.Advance(59 * time.Second)

	r := e.restart()
	r.restore()
	r.s.Sweep(ctx)
	r.clock.Advance(59 * time.Second)
	r.s.Sweep(ctx)
	if _, err := r.s.Held(c.RunID, c.LeaseToken); err != nil {
		t.Fatalf("lease lost inside its fresh window: %v", err)
	}
	r.clock.Advance(2 * time.Second)
	r.s.Sweep(ctx)
	if _, err := r.s.Held(c.RunID, c.LeaseToken); !errors.Is(err, queue.ErrStaleLease) {
		t.Fatalf("lease outlived its window: %v", err)
	}
	if q := r.ofType(res.SessionID, session.TypeRunQueued); len(q) != 2 || decode[session.RunQueued](t, q[1]).Attempt != 2 {
		t.Fatalf("expiry after a restart: %d run_queued", len(q))
	}
}

func TestRestore_CatchesUpASessionWhoseSummaryLagsTheTranscript(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.start("x")
	if err := e.j.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	e.store.FailPutSummaries(100000)
	c := e.mustClaim()
	e.post(res.SessionID, "during")

	r := e.crash()
	if err := r.j.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if s := r.summary(res.SessionID); s.CurrentRun.State != session.RunStateQueued {
		t.Fatalf("setup: the stored summary is not stale: %+v", s.CurrentRun)
	}
	if err := r.s.Restore(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := r.s.Heartbeat(ctx, c.RunID, c.LeaseToken); err != nil {
		t.Fatalf("token after catching up: %v", err)
	}
	if s := r.summary(res.SessionID); !s.FollowUpPending || s.LastSeq != 5 {
		t.Fatalf("summary %+v", s)
	}
	if r.claim() != nil {
		t.Fatal("the claimed run is in the queue again")
	}
}

func TestRestore_HaltedEndsEverythingAbortedAndResumesNothingAfterwards(t *testing.T) {
	e := newEnv(t)
	claimed := e.start("claimed")
	queued := e.start("queued")
	c := e.mustClaim()
	if c.SessionID != claimed.SessionID {
		t.Fatal("claim order")
	}
	e.heartbeat(c)
	e.mode.halted.Store(true)

	r := e.restart()
	r.restore()
	assertEnded(t, r, queued.SessionID, session.OutcomeAborted, session.ReasonHalted, "kaddie-sessions")
	assertEnded(t, r, claimed.SessionID, session.OutcomeAborted, session.ReasonHalted, "kaddie-sessions")
	if _, err := r.s.Claim(context.Background(), "", 0); !errors.Is(err, queue.ErrHalted) {
		t.Fatalf("claim: %v", err)
	}
	r.mode.halted.Store(false)
	if r.claim() != nil {
		t.Fatal("returning to Enabled resumed an aborted run")
	}
}

func TestRestore_NoFollowUpWhileHalted(t *testing.T) {
	e := newEnv(t)
	res := e.start("x")
	c := e.mustClaim()
	e.post(res.SessionID, "during")
	e.endWithoutFollowUp(res.SessionID, c)
	e.mode.halted.Store(true)

	r := e.restart()
	r.restore()
	if n := len(r.ofType(res.SessionID, session.TypeRunQueued)); n != 1 {
		t.Fatalf("%d run_queued", n)
	}
}

func TestRestore_RebuildsTheTriggerBudget(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxTriggerRunsPerDay = 2 })
	e.startTrigger("a")
	e.startTrigger("b")

	r := e.restart()
	r.restore()
	if _, err := r.s.StartSession(context.Background(), queue.StartInput{Input: queue.Input{Source: session.SourceTrigger, Trigger: "c"}}); !errors.Is(err, queue.ErrBudget) {
		t.Fatalf("third trigger start after a restart: %v", err)
	}
	if _, err := r.s.StartSession(context.Background(), human("ann", "humans are free")); err != nil {
		t.Fatal(err)
	}
}

func TestRestore_SkipsReservedDocumentsAndFinishedSessions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.start("x")
	mustEnd(t, e, e.mustClaim(), session.OutcomeCompleted, "Done")
	if err := e.inner.PutSummary(ctx, "tri_abc", []byte(`{"anything":true}`)); err != nil {
		t.Fatal(err)
	}

	r := e.restart()
	r.restore()
	if r.claim() != nil || len(r.j.Snapshot()) != 1 || r.summary(res.SessionID).LastRun == nil {
		t.Fatal("unexpected state")
	}
}

func TestRestore_DoesNotScanTheRunsRecords(t *testing.T) {
	e := newEnv(t)
	res := e.start("x")
	c := e.mustClaim()
	e.post(res.SessionID, "mid-run")
	for i := range 20 {
		if _, err := e.s.Append(context.Background(), c.RunID, c.LeaseToken, uint64(i+1), []session.Draft{agentDraft("llm_turn", i)}); err != nil {
			t.Fatal(err)
		}
	}

	r := e.restart()
	r.restore()
	sum := r.summary(res.SessionID)
	for _, from := range r.store.ReadFromSeqs() {
		if from+1 < sum.LastSeq {
			t.Fatalf("Restore read the transcript from seq %d, before the tail anchor %d", from, sum.LastSeq)
		}
	}
	if _, err := r.s.Heartbeat(context.Background(), c.RunID, c.LeaseToken); err != nil {
		t.Fatalf("the old token after a restart: %v", err)
	}
}

func TestRestore_RebuildsAThousandRunningSessionsOnTheFilesystemDriverWithinTenSeconds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds 1000 sessions on disk")
	}
	const n = 1000
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = n })
	claims := make([]*queue.Claim, 0, n)
	for range n {
		res := e.start("investigate")
		claims = append(claims, e.mustClaim())
		e.post(res.SessionID, "mid-run")
	}

	r := e.restart()
	began := time.Now()
	r.restore()
	took := time.Since(began)
	t.Logf("Load and Restore of %d sessions with a claimed run: %s", n, took)
	if took > 10*time.Second {
		t.Fatalf("rebuild took %s, want under 10s", took)
	}
	for _, c := range claims {
		if _, err := r.s.Heartbeat(context.Background(), c.RunID, c.LeaseToken); err != nil {
			t.Fatalf("token of %s after the rebuild: %v", c.SessionID, err)
		}
	}
}
