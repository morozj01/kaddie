package queue_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

func (e *env) appendBatch(c *queue.Claim, batch uint64, n int) (journal.Result, error) {
	return e.s.Append(context.Background(), c.RunID, c.LeaseToken, batch, []session.Draft{agentDraft("llm_turn", n)})
}

func TestAppendStampsTheRunAndActorAndMovesToRunning(t *testing.T) {
	e := newEnv(t)
	res := e.start("x")
	c := e.mustClaim()
	forged := agentDraft("llm_turn", 1)
	forged.Actor, forged.Run = "human:ann", "run_other"

	r, err := e.s.Append(context.Background(), c.RunID, c.LeaseToken, 1, []session.Draft{forged, agentDraft("tool_call", 2)})
	if err != nil || r.FirstSeq != 5 || r.LastSeq != 6 {
		t.Fatalf("append %+v %v", r, err)
	}
	for _, rec := range e.records(res.SessionID)[4:] {
		if rec.Actor != "kaddie-agent" || rec.Run != c.RunID {
			t.Fatalf("record %d actor %q run %q", rec.Seq, rec.Actor, rec.Run)
		}
	}
	if err := e.j.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.summary(res.SessionID).CurrentRun.State; got != session.RunStateRunning {
		t.Fatalf("state %s", got)
	}
}

func TestAppendRefusesWhatTheAgentMayNotWrite(t *testing.T) {
	e := newEnv(t)
	res := e.start("x")
	c := e.mustClaim()
	before := e.storedLines(res.SessionID)
	for name, d := range map[string]session.Draft{
		"reserved type": agentDraft("run_ended", 1),
		"message":       agentDraft("message", 1),
		"bad type":      agentDraft("Bad-Type", 1),
		"not an object": {Type: "llm_turn", Data: []byte(`[1]`)},
		"bad tool_call": {Type: "tool_call", Data: []byte(`{"namespaces":"web"}`)},
	} {
		if _, err := e.s.Append(context.Background(), c.RunID, c.LeaseToken, 1, []session.Draft{d}); !errors.Is(err, session.ErrInvalidRecord) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.s.Append(context.Background(), c.RunID, c.LeaseToken, 1, nil); !errors.Is(err, queue.ErrInvalidArgument) {
		t.Errorf("empty batch: %v", err)
	}
	if e.storedLines(res.SessionID) != before {
		t.Fatal("a refused batch was stored")
	}
}

func TestAppendHonoursTheStoreSizeLimits(t *testing.T) {
	e := newEnv(t)
	res := e.start("x")
	c := e.mustClaim()
	used := e.summary(res.SessionID).Counts.Bytes
	e.store.SetCapabilities(sessionstore.Capabilities{MaxLineBytes: 600, MaxSessionBytes: used + 500})

	big := agentDraft("llm_turn", 1)
	big.Data = []byte(`{"text":"` + strings.Repeat("x", 700) + `"}`)
	if _, err := e.s.Append(context.Background(), c.RunID, c.LeaseToken, 1, []session.Draft{big}); !errors.Is(err, journal.ErrTooLarge) {
		t.Fatalf("big line: %v", err)
	}
	if _, err := e.appendBatch(c, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := e.appendBatch(c, 2, 2); !errors.Is(err, journal.ErrSessionTooLarge) {
		t.Fatalf("session over its size: %v", err)
	}
}

func TestHS8_AppendBatchSeqRetryIsStoredOnce(t *testing.T) {
	e := newEnv(t)
	res := e.start("x")
	c := e.mustClaim()

	first, err := e.appendBatch(c, 1, 1)
	if err != nil || first.Replayed {
		t.Fatalf("first %+v %v", first, err)
	}
	again, err := e.appendBatch(c, 1, 1)
	if err != nil || !again.Replayed || again.FirstSeq != first.FirstSeq || again.LastSeq != first.LastSeq {
		t.Fatalf("repeat %+v %v", again, err)
	}
	if _, err := e.appendBatch(c, 3, 3); !errors.Is(err, queue.ErrInvalidArgument) {
		t.Fatalf("skipped batchSeq: %v", err)
	}
	if _, err := e.appendBatch(c, 0, 0); !errors.Is(err, queue.ErrInvalidArgument) {
		t.Fatalf("batchSeq 0: %v", err)
	}
	second, err := e.appendBatch(c, 2, 2)
	if err != nil || second.FirstSeq != first.LastSeq+1 {
		t.Fatalf("second %+v %v", second, err)
	}
	if n := len(e.ofType(res.SessionID, "llm_turn")); n != 2 {
		t.Fatalf("%d llm_turn records, want 2", n)
	}
}

func TestHS8_BatchSeqCountsFromOnePerAttempt(t *testing.T) {
	e := newEnv(t)
	e.start("x")
	c1 := e.mustClaim()
	if _, err := e.appendBatch(c1, 1, 1); err != nil {
		t.Fatal(err)
	}
	e.expire(c1)
	c2 := e.mustClaim()
	if _, err := e.appendBatch(c2, 2, 1); !errors.Is(err, queue.ErrInvalidArgument) {
		t.Fatalf("batchSeq 2 first in an attempt: %v", err)
	}
	if _, err := e.appendBatch(c2, 1, 1); err != nil {
		t.Fatalf("batchSeq 1 in attempt 2: %v", err)
	}
}

func TestHS8_DroppedResponseAfterADurableWriteIsStoredOnce(t *testing.T) {
	for name, fault := range map[string]journaltest.Fault{
		"timeout after the lines were stored": journaltest.DropAfterWrite,
		"timeout before anything was stored":  journaltest.Hang,
		"error before the write":              journaltest.FailBeforeWrite,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			res := e.start("x")
			c := e.mustClaim()
			e.store.FailAppends(fault, 1)

			if _, err := e.appendBatch(c, 1, 1); !errors.Is(err, journal.ErrStoreUnavailable) {
				t.Fatalf("append: %v", err)
			}
			r, err := e.appendBatch(c, 1, 1)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if wantReplayed := fault == journaltest.DropAfterWrite; r.Replayed != wantReplayed {
				t.Fatalf("replayed %v", r.Replayed)
			}
			if n := len(e.ofType(res.SessionID, "llm_turn")); n != 1 {
				t.Fatalf("%d llm_turn records, want 1", n)
			}
			if _, err := e.appendBatch(c, 1, 1); err != nil {
				t.Fatalf("a third repeat: %v", err)
			}
			if _, err := e.appendBatch(c, 2, 2); err != nil {
				t.Fatalf("next batch: %v", err)
			}
			if n := len(e.ofType(res.SessionID, "llm_turn")); n != 2 {
				t.Fatalf("%d llm_turn records, want 2", n)
			}
		})
	}
}

func TestHS8_StartSessionClientRequestIDCreatesOneSession(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	in := human("ann", "hello")
	in.ClientRequestID = "6f9f8a52-0000-4000-8000-000000000001"

	a, err := e.s.StartSession(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.s.StartSession(ctx, in)
	if err != nil || !b.Replayed || b.SessionID != a.SessionID || b.RunID != a.RunID || b.Seq != a.Seq {
		t.Fatalf("repeat %+v %v", b, err)
	}
	if len(e.j.Snapshot()) != 1 || e.storedLines(a.SessionID) != 3 {
		t.Fatal("a repeat created another session")
	}
	in.ClientRequestID = "other"
	if c, err := e.s.StartSession(ctx, in); err != nil || c.SessionID == a.SessionID {
		t.Fatalf("a different request id: %+v %v", c, err)
	}
}

func TestHS8_AClientRequestIDNeverReplaysAnotherUsersStart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const id = "6f9f8a52-0000-4000-8000-000000000002"
	ann := human("ann", "hello")
	ann.ClientRequestID = id
	bob := human("bob", "hello")
	bob.ClientRequestID = id

	a, err := e.s.StartSession(ctx, ann)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := e.s.RememberedStart(bob.Input); ok {
		t.Fatalf("bob was answered with ann's start: %+v", r)
	}
	b, err := e.s.StartSession(ctx, bob)
	if err != nil || b.Replayed || b.SessionID == a.SessionID {
		t.Fatalf("bob's start under ann's request id: %+v %v", b, err)
	}
	if len(e.j.Snapshot()) != 2 {
		t.Fatalf("%d sessions, want one each", len(e.j.Snapshot()))
	}
}

func TestHS8_StartSessionRetriedAfterAFailedAppendCreatesOneSession(t *testing.T) {
	for name, fault := range map[string]journaltest.Fault{
		"response dropped after the write": journaltest.DropAfterWrite,
		"timeout, nothing stored":          journaltest.Hang,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			in := human("ann", "hello")
			in.ClientRequestID = "req-1"
			e.store.FailAppends(fault, 1)

			if _, err := e.s.StartSession(ctx, in); !errors.Is(err, journal.ErrStoreUnavailable) {
				t.Fatalf("start: %v", err)
			}
			res, err := e.s.StartSession(ctx, in)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if snap := e.j.Snapshot(); len(snap) != 1 || snap[0].ID != res.SessionID || e.storedLines(res.SessionID) != 3 {
				t.Fatalf("sessions %d", len(snap))
			}
			c := e.mustClaim()
			if c.RunID != res.RunID {
				t.Fatal("the retried start's run was not queued")
			}
			if e.claim() != nil {
				t.Fatal("a second run exists")
			}
		})
	}
}

func TestHS8_PostInputClientRequestIDStoresOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.start("x")
	in := queue.Input{Source: session.SourceHuman, User: "ann", Text: "more", ClientRequestID: "req-1"}

	e.store.FailAppends(journaltest.DropAfterWrite, 1)
	if _, err := e.s.PostInput(ctx, res.SessionID, in); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("post: %v", err)
	}
	p, err := e.s.PostInput(ctx, res.SessionID, in)
	if err != nil || !p.Replayed {
		t.Fatalf("retry %+v %v", p, err)
	}
	p2, err := e.s.PostInput(ctx, res.SessionID, in)
	if err != nil || !p2.Replayed || p2.Seq != p.Seq {
		t.Fatalf("repeat %+v %v", p2, err)
	}
	if n := len(e.ofType(res.SessionID, session.TypeMessage)); n != 2 {
		t.Fatalf("%d messages", n)
	}
}

func TestHS8_AClientRequestIDNeverReplaysAnotherUsersPost(t *testing.T) {
	for name, annUnknown := range map[string]bool{
		"after ann's post was acknowledged":    false,
		"after ann's post had unknown outcome": true,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			ctx := context.Background()
			res := e.start("x")
			ann := queue.Input{Source: session.SourceHuman, User: "ann", Text: "from ann", ClientRequestID: "req-1"}
			bob := ann
			bob.User, bob.Text = "bob", "from bob"

			if annUnknown {
				e.store.FailAppends(journaltest.DropAfterWrite, 1)
			}
			if _, err := e.s.PostInput(ctx, res.SessionID, ann); err != nil && !annUnknown {
				t.Fatal(err)
			}
			b, err := e.s.PostInput(ctx, res.SessionID, bob)
			if err != nil || b.Replayed {
				t.Fatalf("bob's post under ann's request id: %+v %v", b, err)
			}
			msgs := e.ofType(res.SessionID, session.TypeMessage)
			if last := msgs[len(msgs)-1]; len(msgs) != 3 || last.Actor != "human:bob" || last.Seq != b.Seq {
				t.Fatalf("messages %+v, bob's post %+v", msgs, b)
			}
		})
	}
}

func TestStoreFailure_ATimedOutAppendIsUnsyncedUntilTheNextWriteResyncsIt(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.start("x")
	e.store.FailAppends(journaltest.Hang, 1)

	in := queue.Input{Source: session.SourceHuman, User: "ann", Text: "lost"}
	if _, err := e.s.PostInput(ctx, res.SessionID, in); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("post: %v", err)
	}
	if got := gaugeValue(t, e.jm.Unsynced); got != 1 {
		t.Fatalf("unsynced %v", got)
	}
	e.store.FailAppends(journaltest.FailBeforeWrite, 1)
	c, err := e.s.Claim(ctx, "", 0)
	if !errors.Is(err, journal.ErrStoreUnavailable) || c != nil {
		t.Fatalf("claim during the outage: %+v %v", c, err)
	}
	if got := gaugeValue(t, e.jm.Unsynced); got != 1 {
		t.Fatalf("unsynced %v", got)
	}

	if got := e.mustClaim(); got.RunID != res.RunID {
		t.Fatal("the run was lost to the failed claim")
	}
	if got := gaugeValue(t, e.jm.Unsynced); got != 0 {
		t.Fatalf("unsynced %v after the resync", got)
	}
}

func TestStoreFailure_EndRunRetrySucceedsExactlyOnce(t *testing.T) {
	for name, fault := range map[string]journaltest.Fault{
		"lines stored": journaltest.DropAfterWrite,
		"not stored":   journaltest.Hang,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			res := e.start("x")
			c := e.mustClaim()
			e.post(res.SessionID, "during")
			e.store.FailAppends(fault, 1)

			if err := e.end(c, session.OutcomeCompleted, "Done"); !errors.Is(err, journal.ErrStoreUnavailable) {
				t.Fatalf("end: %v", err)
			}
			if _, err := e.s.Held(c.RunID, c.LeaseToken); err != nil {
				t.Fatalf("the run lost its lease because a write failed: %v", err)
			}
			if err := e.end(c, session.OutcomeCompleted, "Done"); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if err := e.end(c, session.OutcomeCompleted, "Done"); err != nil {
				t.Fatalf("repeat: %v", err)
			}
			if n := len(e.ofType(res.SessionID, session.TypeRunEnded)); n != 1 {
				t.Fatalf("%d run_ended", n)
			}
			if n := len(e.ofType(res.SessionID, session.TypeRunQueued)); n != 2 {
				t.Fatalf("%d run_queued, want the start and one follow-up", n)
			}
			if got := e.mustClaim(); got.RunID == c.RunID || got.SessionID != res.SessionID {
				t.Fatalf("follow-up claim %+v", got)
			}
			if counterValue(t, e.qm, "Completed", "Done") != 1 {
				t.Fatal("runs_total")
			}
		})
	}
}

func TestStoreFailure_AFailedClaimLeavesTheRunAtItsQueuePosition(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = 1 })
	a := e.start("a")
	e.clock.Advance(1)
	e.start("b")
	e.store.FailAppends(journaltest.FailBeforeWrite, 1)

	if _, err := e.s.Claim(context.Background(), "", 0); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("claim: %v", err)
	}
	if c := e.mustClaim(); c.RunID != a.RunID {
		t.Fatalf("claimed %s, want the original head of the queue", c.RunID)
	}
}

func TestStoreFailure_AClaimWhoseResponseWasLostCostsTheRunAnAttemptNotItsPlace(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.start("a")
	b := e.start("b")
	e.store.FailAppends(journaltest.DropAfterWrite, 1)

	if _, err := e.s.Claim(ctx, "", 0); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("claim: %v", err)
	}
	got := e.mustClaim()
	if got.RunID != b.RunID {
		t.Fatalf("claimed %s: the run whose claim is durable but unseen must not be handed out again", got.RunID)
	}
	e.expire(got)
	if s := e.summary(a.SessionID); s.CurrentRun == nil || s.CurrentRun.State != session.RunStateQueued || s.CurrentRun.Attempt != 2 {
		t.Fatalf("run a after its lease ran out: %+v", s.CurrentRun)
	}
	if again := e.mustClaim(); again.Attempt != 2 {
		t.Fatalf("claim %+v", again)
	}
}

func TestHS3_ConflictCallsOnConflictOnceAndStoresNothingMore(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.start("x")
	lines := e.storedLines(res.SessionID)
	e.store.FailAppends(journaltest.Conflict, 1)

	_, err := e.s.PostInput(ctx, res.SessionID, queue.Input{Source: session.SourceHuman, User: "ann", Text: "stale leader"})
	if !errors.Is(err, journal.ErrLostLeadership) {
		t.Fatalf("post: %v", err)
	}
	if _, err := e.s.StartSession(ctx, human("ann", "another")); !errors.Is(err, journal.ErrLostLeadership) {
		t.Fatalf("start: %v", err)
	}
	if _, err := e.s.Claim(ctx, "", 0); !errors.Is(err, journal.ErrLostLeadership) {
		t.Fatalf("claim: %v", err)
	}
	if e.conflicts.Load() != 1 {
		t.Fatalf("OnConflict called %d times", e.conflicts.Load())
	}
	if e.storedLines(res.SessionID) != lines || len(e.j.Snapshot()) != 1 {
		t.Fatal("a fenced leader stored something")
	}
}

func TestHT33_QueuePart_AnExpiredLeaseIsFencedOnEveryCall(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.start("x")
	old := e.mustClaim()
	if _, err := e.appendBatch(old, 1, 1); err != nil {
		t.Fatal(err)
	}
	e.expire(old)
	sizeAfterExpiry := e.storedLines(res.SessionID)

	check := func(label string) {
		t.Helper()
		if _, err := e.s.Heartbeat(ctx, old.RunID, old.LeaseToken); !errors.Is(err, queue.ErrStaleLease) {
			t.Errorf("%s: Heartbeat %v", label, err)
		}
		if _, err := e.appendBatch(old, 2, 2); !errors.Is(err, queue.ErrStaleLease) {
			t.Errorf("%s: Append %v", label, err)
		}
		if err := e.end(old, session.OutcomeCompleted, "Done"); !errors.Is(err, queue.ErrStaleLease) {
			t.Errorf("%s: EndRun %v", label, err)
		}
		if _, err := e.s.Held(old.RunID, old.LeaseToken); !errors.Is(err, queue.ErrStaleLease) {
			t.Errorf("%s: Held %v", label, err)
		}
	}
	check("requeued")
	if e.storedLines(res.SessionID) != sizeAfterExpiry {
		t.Fatal("the old token stored something")
	}

	fresh := e.mustClaim()
	check("reclaimed")
	if _, err := e.s.Heartbeat(ctx, fresh.RunID, "not-a-token"); !errors.Is(err, queue.ErrStaleLease) {
		t.Fatalf("garbage token: %v", err)
	}
	if _, err := e.s.Heartbeat(ctx, "run_unknown", fresh.LeaseToken); !errors.Is(err, queue.ErrStaleLease) {
		t.Fatalf("unknown run: %v", err)
	}
	if _, err := e.appendBatch(fresh, 1, 9); err != nil {
		t.Fatal(err)
	}
	mustEnd(t, e, fresh, session.OutcomeCompleted, "Done")
	check("ended")

	for _, rec := range e.ofType(res.SessionID, "llm_turn") {
		if decode[map[string]int](t, rec)["n"] == 2 {
			t.Fatalf("record %d came from a stale token", rec.Seq)
		}
	}
	if n := len(e.ofType(res.SessionID, "llm_turn")); n != 2 {
		t.Fatalf("%d llm_turn records", n)
	}
}

func TestHT34_SessionsPart_ARunWhoseAgentNeverHeartbeatsEndsFailedResumeLimit(t *testing.T) {
	e := newEnv(t)
	res := e.start("x")
	for range 3 {
		e.expire(e.mustClaim())
	}
	if e.claim() != nil {
		t.Fatal("the run was offered a fourth time")
	}

	var claimed, queued []int
	for _, rec := range e.records(res.SessionID) {
		switch rec.Type {
		case session.TypeRunClaimed:
			claimed = append(claimed, decode[session.RunClaimed](t, rec).Attempt)
		case session.TypeRunQueued:
			queued = append(queued, decode[session.RunQueued](t, rec).Attempt)
		}
		if rec.Run != "" && rec.Run != res.RunID {
			t.Fatalf("run id changed to %s", rec.Run)
		}
	}
	if !equalInts(claimed, []int{1, 2, 3}) || !equalInts(queued, []int{1, 2, 3}) {
		t.Fatalf("claimed attempts %v queued attempts %v", claimed, queued)
	}
	assertEnded(t, e, res.SessionID, session.OutcomeFailed, session.ReasonResumeLimit, "kaddie-sessions")
	if d := decode[session.RunEnded](t, e.ofType(res.SessionID, session.TypeRunEnded)[0]); d.Attempt != 3 {
		t.Fatalf("attempt %d", d.Attempt)
	}
	if counterValue(t, e.qm, "Failed", "ResumeLimit") != 1 {
		t.Fatal("runs_total")
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestConcurrentWritersKeepEveryChainIntactAndTheSummaryEqualToItsFold(t *testing.T) {
	const sessions, appends, posts = 6, 25, 10
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = sessions })
	ctx := context.Background()
	var claims []*queue.Claim
	for range sessions {
		e.start("x")
	}
	for range sessions {
		claims = append(claims, e.mustClaim())
	}

	stop := make(chan struct{})
	var sweeper sync.WaitGroup
	sweeper.Add(1)
	go func() {
		defer sweeper.Done()
		for {
			select {
			case <-stop:
				return
			default:
				e.s.Sweep(ctx)
			}
		}
	}()

	var wg sync.WaitGroup
	for _, c := range claims {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for i := range appends {
				if _, err := e.appendBatch(c, uint64(i+1), i); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range posts {
				if _, err := e.s.PostInput(ctx, c.SessionID, queue.Input{Source: session.SourceHuman, User: "ann", Text: "more"}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range posts {
				if _, err := e.s.Heartbeat(ctx, c.RunID, c.LeaseToken); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	sweeper.Wait()

	for _, c := range claims {
		mustEnd(t, e, c, session.OutcomeCompleted, "Done")
	}
	for _, c := range claims {
		page, err := e.j.Read(ctx, c.SessionID, 1, 0, 0, 0)
		if err != nil || page.Integrity != session.IntegrityOk {
			t.Fatalf("read %s: %v %s", c.SessionID, err, page.Integrity)
		}
		want, err := session.Rebuild(c.SessionID, page.Lines)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(want, e.summary(c.SessionID)); diff != "" {
			t.Fatalf("summary differs from its fold (-fold +journal):\n%s", diff)
		}
		if want.LastSeq != uint64(3+1+appends+posts+2) {
			t.Fatalf("lastSeq %d", want.LastSeq)
		}
	}
}
