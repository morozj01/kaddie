package queue_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
)

func TestStartSessionWritesOneAppendWithTheTabledRecords(t *testing.T) {
	e := newEnv(t)
	res := e.start("why is web crashing")
	recs := e.records(res.SessionID)
	if len(recs) != 3 || recs[0].Type != session.TypeSessionStarted || recs[1].Type != session.TypeMessage || recs[2].Type != session.TypeRunQueued {
		t.Fatalf("records %+v", recs)
	}
	if recs[0].Actor != "human:ann" || recs[1].Actor != "human:ann" || recs[2].Actor != "kaddie-sessions" || recs[2].Run != res.RunID {
		t.Fatalf("actors %q %q %q run %q", recs[0].Actor, recs[1].Actor, recs[2].Actor, recs[2].Run)
	}
	q := decode[session.RunQueued](t, recs[2])
	if q.Attempt != 1 || q.QueuedBy != session.QueuedByHuman || q.Reason != session.ReasonStart || q.InputThroughSeq != 2 || res.Seq != 2 {
		t.Fatalf("run_queued %+v seq %d", q, res.Seq)
	}
	if s := e.summary(res.SessionID); s.Title != "why is web crashing" || s.Counts.Runs != 1 {
		t.Fatalf("summary %+v", s)
	}
}

func TestStartSessionFromATriggerNamesItsSignal(t *testing.T) {
	e := newEnv(t)
	res := e.startTrigger("crashloop")
	recs := e.records(res.SessionID)
	if recs[0].Actor != "trigger:crashloop" || recs[1].Type != session.TypeSignal || recs[1].Actor != "trigger:crashloop" {
		t.Fatalf("records %+v", recs)
	}
	s := e.summary(res.SessionID)
	if s.Source != session.SourceTrigger || s.Title != "crashloop: Pod/web/p1" || len(s.Objects) != 1 {
		t.Fatalf("summary %+v", s)
	}
	if decode[session.RunQueued](t, recs[2]).QueuedBy != session.QueuedByTrigger {
		t.Fatal("queuedBy")
	}
}

func TestStartSessionsAreCountedBySourceAndOutcome(t *testing.T) {
	e := newEnv(t)
	count := func(source session.Source, outcome string) float64 {
		return testutil.ToFloat64(e.qm.Sessions.WithLabelValues(string(source), outcome))
	}
	e.start("why is web crashing")
	e.startTrigger("crashloop")
	for _, in := range []queue.Input{{Source: session.SourceHuman}, {Source: "Robot"}} {
		if _, err := e.s.StartSession(context.Background(), queue.StartInput{Input: in}); err == nil {
			t.Fatalf("a start %+v was accepted", in)
		}
	}
	if n := testutil.CollectAndCount(e.qm.Sessions); n != 3 {
		t.Errorf("%d series, want 3: an invalid source must not become a label", n)
	}
	for _, c := range []struct {
		source  session.Source
		outcome string
		want    float64
	}{
		{session.SourceHuman, "Started", 1},
		{session.SourceTrigger, "Started", 1},
		{session.SourceHuman, "Refused", 1},
	} {
		if got := count(c.source, c.outcome); got != c.want {
			t.Errorf("kaddie_sessions_sessions_total{source=%q,outcome=%q} = %v, want %v", c.source, c.outcome, got, c.want)
		}
	}
}

func TestBadInputIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for name, in := range map[string]queue.StartInput{
		"no user":      {Input: queue.Input{Source: session.SourceHuman, Text: "x"}},
		"no text":      {Input: queue.Input{Source: session.SourceHuman, User: "ann"}},
		"no trigger":   {Input: queue.Input{Source: session.SourceTrigger}},
		"unknown kind": {Input: queue.Input{Source: "Robot"}},
	} {
		if _, err := e.s.StartSession(ctx, in); !errors.Is(err, queue.ErrInvalidArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(e.j.Snapshot()) != 0 {
		t.Fatal("a session was created")
	}
}

func TestHS5_EveryTabledTransitionWritesItsRecord(t *testing.T) {
	type step struct {
		name string
		run  func(t *testing.T, e *env, res queue.StartResult)
	}
	lastRecord := func(e *env, sid string) session.Record {
		recs := e.records(sid)
		return recs[len(recs)-1]
	}
	steps := []step{
		{"Queued to Claimed writes run_claimed", func(t *testing.T, e *env, res queue.StartResult) {
			c := e.mustClaim()
			rec := lastRecord(e, res.SessionID)
			d := decode[session.RunClaimed](t, rec)
			if rec.Type != session.TypeRunClaimed || rec.Run != res.RunID || d.Attempt != 1 || d.LeaseSeconds != 60 || d.LeaseTokenHash != "sha256:"+sha(c.LeaseToken) {
				t.Fatalf("record %+v %+v", rec, d)
			}
			if got := e.summary(res.SessionID).CurrentRun.State; got != session.RunStateClaimed {
				t.Fatalf("state %s", got)
			}
		}},
		{"Claimed to Running writes no record", func(t *testing.T, e *env, res queue.StartResult) {
			c := e.mustClaim()
			before := e.summary(res.SessionID).LastSeq
			e.heartbeat(c)
			s := e.summary(res.SessionID)
			if s.LastSeq != before || s.CurrentRun.State != session.RunStateRunning {
				t.Fatalf("seq %d->%d state %s", before, s.LastSeq, s.CurrentRun.State)
			}
		}},
		{"Claimed expiry requeues with attempt+1", func(t *testing.T, e *env, res queue.StartResult) {
			c := e.mustClaim()
			e.expire(c)
			q := decode[session.RunQueued](t, lastRecord(e, res.SessionID))
			if q.Attempt != 2 || q.Reason != session.ReasonLeaseLost || lastRecord(e, res.SessionID).Run != res.RunID {
				t.Fatalf("run_queued %+v", q)
			}
		}},
		{"Running expiry requeues with attempt+1", func(t *testing.T, e *env, res queue.StartResult) {
			c := e.mustClaim()
			e.heartbeat(c)
			e.expire(c)
			if q := decode[session.RunQueued](t, lastRecord(e, res.SessionID)); q.Attempt != 2 || q.Reason != session.ReasonLeaseLost {
				t.Fatalf("run_queued %+v", q)
			}
			if got := e.summary(res.SessionID).CurrentRun.State; got != session.RunStateQueued {
				t.Fatalf("state %s", got)
			}
		}},
		{"Last-attempt expiry fails with ResumeLimit", func(t *testing.T, e *env, res queue.StartResult) {
			for range 3 {
				e.expire(e.mustClaim())
			}
			ended := decode[session.RunEnded](t, lastRecord(e, res.SessionID))
			if ended.Outcome != session.OutcomeFailed || ended.Reason != session.ReasonResumeLimit || ended.Attempt != 3 {
				t.Fatalf("run_ended %+v", ended)
			}
		}},
		{"EndRun Completed from Claimed", func(t *testing.T, e *env, res queue.StartResult) {
			c := e.mustClaim()
			mustEnd(t, e, c, session.OutcomeCompleted, "Done")
			assertEnded(t, e, res.SessionID, session.OutcomeCompleted, "Done", actorAgent)
		}},
		{"EndRun Failed from Running", func(t *testing.T, e *env, res queue.StartResult) {
			c := e.mustClaim()
			e.heartbeat(c)
			mustEnd(t, e, c, session.OutcomeFailed, "ContextExhausted")
			assertEnded(t, e, res.SessionID, session.OutcomeFailed, "ContextExhausted", actorAgent)
		}},
		{"EndRun Aborted with Halted from Running", func(t *testing.T, e *env, res queue.StartResult) {
			c := e.mustClaim()
			e.heartbeat(c)
			mustEnd(t, e, c, session.OutcomeAborted, session.ReasonHalted)
			assertEnded(t, e, res.SessionID, session.OutcomeAborted, session.ReasonHalted, actorAgent)
		}},
		{"Queued run aborts when Halted", func(t *testing.T, e *env, res queue.StartResult) {
			e.mode.halted.Store(true)
			e.s.Sweep(context.Background())
			assertEnded(t, e, res.SessionID, session.OutcomeAborted, session.ReasonHalted, "kaddie-sessions")
		}},
		{"Lease expiry while Halted aborts a Claimed run", func(t *testing.T, e *env, res queue.StartResult) {
			c := e.mustClaim()
			e.mode.halted.Store(true)
			e.expire(c)
			assertEnded(t, e, res.SessionID, session.OutcomeAborted, session.ReasonHalted, "kaddie-sessions")
		}},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			e := newEnv(t)
			st.run(t, e, e.start("hello"))
		})
	}
}

const actorAgent = "kaddie-agent"

func mustEnd(t testing.TB, e *env, c *queue.Claim, o session.Outcome, reason string) {
	t.Helper()
	if err := e.end(c, o, reason); err != nil {
		t.Fatal(err)
	}
}

func assertEnded(t *testing.T, e *env, sid string, o session.Outcome, reason, actor string) {
	t.Helper()
	recs := e.ofType(sid, session.TypeRunEnded)
	if len(recs) != 1 {
		t.Fatalf("%d run_ended records", len(recs))
	}
	d := decode[session.RunEnded](t, recs[0])
	if d.Outcome != o || d.Reason != reason || recs[0].Actor != actor {
		t.Fatalf("run_ended %+v by %s", d, recs[0].Actor)
	}
	s := e.summary(sid)
	if s.CurrentRun != nil || s.LastRun == nil || s.LastRun.Outcome != o {
		t.Fatalf("summary %+v", s)
	}
}

func TestHS5_RefusedMovesChangeNothing(t *testing.T) {
	e := newEnv(t)
	res := e.start("hello")
	c := e.mustClaim()
	before := e.summary(res.SessionID).LastSeq

	if err := e.end(c, session.OutcomeAborted, "UserStopped"); !errors.Is(err, queue.ErrInvalidArgument) {
		t.Fatalf("Aborted for another reason: %v", err)
	}
	if err := e.end(c, session.OutcomeCompleted, "not a token"); !errors.Is(err, queue.ErrInvalidArgument) {
		t.Fatalf("bad reason: %v", err)
	}
	if err := e.s.EndRun(context.Background(), c.RunID, c.LeaseToken, queue.End{Outcome: session.OutcomeCompleted, Reason: "Done", Summary: string(make([]rune, 2001))}); !errors.Is(err, journal.ErrTooLarge) {
		t.Fatalf("long summary: %v", err)
	}
	if e.summary(res.SessionID).LastSeq != before {
		t.Fatal("a refused EndRun wrote a record")
	}

	mustEnd(t, e, c, session.OutcomeCompleted, "Done")
	if err := e.end(c, session.OutcomeFailed, "Late"); !errors.Is(err, queue.ErrStaleLease) {
		t.Fatalf("a terminal run changed: %v", err)
	}
	if got := e.summary(res.SessionID).LastRun.Outcome; got != session.OutcomeCompleted {
		t.Fatalf("outcome %s", got)
	}
}

func TestEndRunRepeatedWithTheSameOutcomeSucceeds(t *testing.T) {
	e := newEnv(t)
	res := e.start("hello")
	c := e.mustClaim()
	mustEnd(t, e, c, session.OutcomeCompleted, "Done")
	mustEnd(t, e, c, session.OutcomeCompleted, "Done")
	if err := e.end(c, session.OutcomeFailed, "Done"); !errors.Is(err, queue.ErrStaleLease) {
		t.Fatalf("a different outcome: %v", err)
	}
	if n := len(e.ofType(res.SessionID, session.TypeRunEnded)); n != 1 {
		t.Fatalf("%d run_ended", n)
	}
}

func TestHS6_AWaitingClaimWakesWithinASecondOfEligibility(t *testing.T) {
	for name, trigger := range map[string]func(e *env, held *queue.Claim){
		"a new run":        func(e *env, _ *queue.Claim) { e.start("second") },
		"a run ending":     func(e *env, held *queue.Claim) { mustEnd(t, e, held, session.OutcomeCompleted, "Done") },
		"a lease expiring": func(e *env, held *queue.Claim) { e.expire(held) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = 1 })
			var held *queue.Claim
			if name != "a new run" {
				e.start("first")
				held = e.mustClaim()
				e.start("second")
			}
			type result struct {
				c    *queue.Claim
				err  error
				took time.Duration
			}
			out := make(chan result, 1)
			begun := time.Now()
			go func() {
				c, err := e.s.Claim(context.Background(), "", 5*time.Second)
				out <- result{c, err, time.Since(begun)}
			}()
			time.Sleep(150 * time.Millisecond)
			made := time.Now()
			trigger(e, held)
			r := <-out
			if r.err != nil || r.c == nil {
				t.Fatalf("claim %+v %v", r.c, r.err)
			}
			if lag := time.Since(made); lag > time.Second {
				t.Fatalf("woke %s after the run became eligible", lag)
			}
		})
	}
}

func TestHS6_AClaimReturnsNilAtItsWaitLimit(t *testing.T) {
	e := newEnv(t)
	begun := time.Now()
	c, err := e.s.Claim(context.Background(), "t", 200*time.Millisecond)
	took := time.Since(begun)
	if c != nil || err != nil {
		t.Fatalf("claim %+v %v", c, err)
	}
	if took < 190*time.Millisecond || took > time.Second {
		t.Fatalf("returned after %s", took)
	}
	capped := newEnv(t, func(c *queue.Config) { c.ClaimMaxWait = 100 * time.Millisecond })
	begun = time.Now()
	if c, err := capped.s.Claim(context.Background(), "", time.Hour); c != nil || err != nil || time.Since(begun) > time.Second {
		t.Fatalf("wait not capped: %+v %v after %s", c, err, time.Since(begun))
	}
}

func TestHS6_ConcurrentClaimersNeverShareARun(t *testing.T) {
	const runs, claimers = 12, 30
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = 100 })
	want := map[string]bool{}
	for range runs {
		want[e.start("x").RunID] = true
	}
	var (
		mu  sync.Mutex
		got = map[string]int{}
		wg  sync.WaitGroup
	)
	for range claimers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := e.s.Claim(context.Background(), "", 100*time.Millisecond)
			if err != nil {
				t.Error(err)
				return
			}
			if c != nil {
				mu.Lock()
				got[c.RunID]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(got) != runs {
		t.Fatalf("%d of %d runs claimed", len(got), runs)
	}
	for id, n := range got {
		if n != 1 || !want[id] {
			t.Fatalf("run %s claimed %d times", id, n)
		}
	}
}

func TestHS6_ARetriedAgentThreadIDReturnsTheSameClaim(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.start("one")
	e.start("two")

	c1, err := e.s.Claim(ctx, "poll-1", 0)
	if err != nil || c1 == nil {
		t.Fatalf("claim %v", err)
	}
	c2, err := e.s.Claim(ctx, "poll-1", 0)
	if err != nil || c2 == nil || c2.RunID != c1.RunID || c2.LeaseToken != c1.LeaseToken || c2.Attempt != 1 {
		t.Fatalf("retry %+v %v", c2, err)
	}
	if n := len(e.ofType(res.SessionID, session.TypeRunClaimed)); n != 1 {
		t.Fatalf("%d run_claimed", n)
	}

	var wg sync.WaitGroup
	tokens := make([]string, 6)
	for i := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := e.s.Claim(ctx, "poll-2", 0)
			if err == nil && c != nil {
				tokens[i] = c.LeaseToken
			}
		}()
	}
	wg.Wait()
	for _, tok := range tokens {
		if tok == "" || tok != tokens[0] {
			t.Fatalf("racing retries of one agentThreadId: %v", tokens)
		}
	}
	if tokens[0] == c1.LeaseToken {
		t.Fatal("a different poll got the first poll's claim")
	}

	e.expire(c1)
	c3, err := e.s.Claim(ctx, "poll-1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if c3 != nil && c3.LeaseToken == c1.LeaseToken {
		t.Fatal("a lost lease was handed out again under its old agentThreadId")
	}
}

func TestClaimOrderIsQueuedAtThenRunID(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = 10 })
	var order []string
	for range 3 {
		order = append(order, e.start("x").RunID)
		e.clock.Advance(10 * time.Millisecond)
	}
	same := e.start("same ms 1").RunID
	same2 := e.start("same ms 2").RunID
	order = append(order, same, same2)
	for i, want := range order {
		if c := e.mustClaim(); c.RunID != want {
			t.Fatalf("claim %d: %s, want %s", i, c.RunID, want)
		}
	}
	if e.claim() != nil {
		t.Fatal("extra run")
	}
}

func TestRequeuedRunKeepsItsPlaceInTheQueue(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = 1 })
	first := e.start("older")
	e.clock.Advance(time.Second)
	e.start("newer")
	c := e.mustClaim()
	if c.RunID != first.RunID {
		t.Fatal("not FIFO")
	}
	e.expire(c)
	if again := e.mustClaim(); again.RunID != first.RunID || again.Attempt != 2 || again.LeaseToken == c.LeaseToken {
		t.Fatalf("requeued run: %+v", again)
	}
}

func TestMaxConcurrentRunsCountsClaimedAndRunning(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = 2 })
	for range 4 {
		e.start("x")
	}
	a, b := e.mustClaim(), e.mustClaim()
	e.heartbeat(b)
	if e.claim() != nil {
		t.Fatal("a third run was claimed past the limit")
	}
	mustEnd(t, e, a, session.OutcomeCompleted, "Done")
	c := e.mustClaim()
	if e.claim() != nil {
		t.Fatal("limit exceeded after a slot was freed")
	}
	e.expire(b)
	e.expire(c)
	if e.claim() == nil {
		t.Fatal("expired leases did not free their slots")
	}
}

func TestHS7_LeaseExpiryWhileHaltedEndsAbortedAndNeverRequeues(t *testing.T) {
	e := newEnv(t)
	res := e.start("hello")
	c := e.mustClaim()
	e.heartbeat(c)
	e.mode.halted.Store(true)
	e.expire(c)

	assertEnded(t, e, res.SessionID, session.OutcomeAborted, session.ReasonHalted, "kaddie-sessions")
	if n := len(e.ofType(res.SessionID, session.TypeRunQueued)); n != 1 {
		t.Fatalf("%d run_queued, want only the first", n)
	}
	if d := decode[session.RunEnded](t, e.ofType(res.SessionID, session.TypeRunEnded)[0]); d.Attempt != 1 {
		t.Fatalf("attempt %d", d.Attempt)
	}
	e.mode.halted.Store(false)
	e.clock.Advance(time.Minute)
	e.s.Sweep(context.Background())
	if e.claim() != nil || len(e.ofType(res.SessionID, session.TypeRunQueued)) != 1 {
		t.Fatal("returning to Enabled resumed the run")
	}
}

func TestHalted_EndsQueuedRunsAndRefusesOnlyTheRightOperations(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	queued := e.start("queued")
	held := e.start("held")
	_ = held
	c := e.mustClaim()
	if c.SessionID != queued.SessionID {
		t.Fatal("unexpected claim order")
	}
	e.heartbeat(c)

	e.mode.halted.Store(true)
	if _, err := e.s.Claim(ctx, "", 0); !errors.Is(err, queue.ErrHalted) {
		t.Fatalf("claim: %v", err)
	}
	if _, err := e.s.StartSession(ctx, human("ann", "x")); !errors.Is(err, queue.ErrHalted) {
		t.Fatalf("start: %v", err)
	}
	if _, err := e.s.PostInput(ctx, queued.SessionID, queue.Input{Source: session.SourceHuman, User: "ann", Text: "x"}); !errors.Is(err, queue.ErrHalted) {
		t.Fatalf("post: %v", err)
	}

	if _, err := e.s.Heartbeat(ctx, c.RunID, c.LeaseToken); err != nil {
		t.Fatalf("heartbeat while Halted: %v", err)
	}
	if _, err := e.s.Append(ctx, c.RunID, c.LeaseToken, 1, []session.Draft{agentDraft("llm_turn", 1)}); err != nil {
		t.Fatalf("append while Halted: %v", err)
	}
	if _, err := e.s.Held(c.RunID, c.LeaseToken); err != nil {
		t.Fatalf("held while Halted: %v", err)
	}
	e.s.Sweep(ctx)
	assertEnded(t, e, held.SessionID, session.OutcomeAborted, session.ReasonHalted, "kaddie-sessions")
	if e.summary(queued.SessionID).CurrentRun == nil {
		t.Fatal("a claimed run was ended by the mode change alone")
	}
	mustEnd(t, e, c, session.OutcomeAborted, session.ReasonHalted)

	e.mode.halted.Store(false)
	e.s.Sweep(ctx)
	if e.claim() != nil {
		t.Fatal("nothing resumes after Halted")
	}
}

func TestHaltedWakesAWaitingClaim(t *testing.T) {
	e := newEnv(t)
	out := make(chan error, 1)
	go func() {
		_, err := e.s.Claim(context.Background(), "", 5*time.Second)
		out <- err
	}()
	time.Sleep(100 * time.Millisecond)
	e.mode.halted.Store(true)
	e.s.Wake()
	select {
	case err := <-out:
		if !errors.Is(err, queue.ErrHalted) {
			t.Fatalf("claim: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("claim still waiting after the mode changed")
	}
}

func TestFollowUp_InputDuringAClaimedRunQueuesExactlyOne(t *testing.T) {
	e := newEnv(t)
	res := e.start("first")
	c := e.mustClaim()
	r1 := e.post(res.SessionID, "also this")
	r2 := e.post(res.SessionID, "and this")
	if r1.RunQueued || !r1.FollowUpPending || r2.RunQueued || !r2.FollowUpPending {
		t.Fatalf("posts %+v %+v", r1, r2)
	}
	if len(e.ofType(res.SessionID, session.TypeRunQueued)) != 1 {
		t.Fatal("input during a run queued a run")
	}

	mustEnd(t, e, c, session.OutcomeCompleted, "Done")
	queued := e.ofType(res.SessionID, session.TypeRunQueued)
	if len(queued) != 2 {
		t.Fatalf("%d run_queued after the run ended", len(queued))
	}
	q := decode[session.RunQueued](t, queued[1])
	if q.Reason != session.ReasonFollowUp || q.Attempt != 1 || q.InputThroughSeq != r2.Seq || q.QueuedBy != session.QueuedByHuman || queued[1].Run == res.RunID {
		t.Fatalf("follow-up %+v run %s", q, queued[1].Run)
	}
	s := e.summary(res.SessionID)
	if s.FollowUpPending || s.CurrentRun == nil || s.CurrentRun.ID != queued[1].Run || s.Counts.Runs != 2 {
		t.Fatalf("summary %+v", s)
	}

	c2 := e.mustClaim()
	if c2.RunID != queued[1].Run {
		t.Fatal("follow-up not claimable")
	}
	mustEnd(t, e, c2, session.OutcomeCompleted, "Done")
	if n := len(e.ofType(res.SessionID, session.TypeRunQueued)); n != 2 || e.claim() != nil {
		t.Fatalf("a second follow-up appeared: %d", n)
	}
}

func TestFollowUp_InputWhileQueuedAndUnclaimedQueuesNone(t *testing.T) {
	e := newEnv(t)
	res := e.start("first")
	p := e.post(res.SessionID, "more before anyone claimed")
	if p.RunQueued || p.FollowUpPending {
		t.Fatalf("post %+v", p)
	}
	c := e.mustClaim()
	mustEnd(t, e, c, session.OutcomeCompleted, "Done")
	if n := len(e.ofType(res.SessionID, session.TypeRunQueued)); n != 1 || e.claim() != nil {
		t.Fatalf("%d run_queued", n)
	}
}

func TestFollowUp_NotOwedAfterAbortOrWhileHaltedAtTheEnd(t *testing.T) {
	e := newEnv(t)
	a := e.start("a")
	c := e.mustClaim()
	e.post(a.SessionID, "during")
	mustEnd(t, e, c, session.OutcomeAborted, session.ReasonHalted)
	if len(e.ofType(a.SessionID, session.TypeRunQueued)) != 1 {
		t.Fatal("Aborted queued a follow-up")
	}

	b := e.start("b")
	cb := e.mustClaim()
	e.post(b.SessionID, "during")
	e.mode.halted.Store(true)
	mustEnd(t, e, cb, session.OutcomeCompleted, "Done")
	if len(e.ofType(b.SessionID, session.TypeRunQueued)) != 1 {
		t.Fatal("a follow-up was queued while Halted")
	}
}

func TestFollowUp_FromASignalIsQueuedByTrigger(t *testing.T) {
	e := newEnv(t)
	res := e.start("human first")
	c := e.mustClaim()
	if p, err := e.signal(res.SessionID); err != nil || !p.FollowUpPending {
		t.Fatalf("signal %+v %v", p, err)
	}
	mustEnd(t, e, c, session.OutcomeFailed, "ContextExhausted")
	q := decode[session.RunQueued](t, e.ofType(res.SessionID, session.TypeRunQueued)[1])
	if q.QueuedBy != session.QueuedByTrigger || q.Reason != session.ReasonFollowUp {
		t.Fatalf("follow-up %+v", q)
	}
}

func TestPostInputToAnIdleSessionQueuesARun(t *testing.T) {
	e := newEnv(t)
	res := e.start("first")
	mustEnd(t, e, e.mustClaim(), session.OutcomeCompleted, "Done")

	p := e.post(res.SessionID, "again")
	if !p.RunQueued || p.RunID == "" || p.RunID == res.RunID || p.FollowUpPending {
		t.Fatalf("post %+v", p)
	}
	recs := e.records(res.SessionID)
	last, input := recs[len(recs)-1], recs[len(recs)-2]
	q := decode[session.RunQueued](t, last)
	if input.Type != session.TypeMessage || q.Reason != session.ReasonMessage || q.InputThroughSeq != input.Seq || last.Run != p.RunID {
		t.Fatalf("records %+v %+v", input, q)
	}

	mustEnd(t, e, e.mustClaim(), session.OutcomeCompleted, "Done")
	sp, err := e.signal(res.SessionID)
	if err != nil || !sp.RunQueued {
		t.Fatalf("signal %+v %v", sp, err)
	}
	recs = e.records(res.SessionID)
	if q := decode[session.RunQueued](t, recs[len(recs)-1]); q.Reason != session.ReasonSignal || q.QueuedBy != session.QueuedByTrigger {
		t.Fatalf("run_queued %+v", q)
	}

	if _, err := e.s.PostInput(context.Background(), "ses_missing", queue.Input{Source: session.SourceHuman, User: "ann", Text: "x"}); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

func TestTriggerBudgetRefusesTriggerRunsButNeverHumansFollowUpsOrRequeues(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxTriggerRunsPerDay = 2; c.MaxConcurrentRuns = 10 })
	ctx := context.Background()
	a := e.startTrigger("t1")
	e.startTrigger("t2")

	before := len(e.j.Snapshot())
	if _, err := e.s.StartSession(ctx, queue.StartInput{Input: queue.Input{Source: session.SourceTrigger, Trigger: "t3"}}); !errors.Is(err, queue.ErrBudget) {
		t.Fatalf("third trigger start: %v", err)
	}
	if len(e.j.Snapshot()) != before {
		t.Fatal("a refused trigger start created a session")
	}
	if _, err := e.s.StartSession(ctx, human("ann", "humans are not limited")); err != nil {
		t.Fatal(err)
	}

	c := e.mustClaim()
	if c.SessionID != a.SessionID {
		t.Fatal("unexpected claim")
	}
	if p, err := e.signal(a.SessionID); err != nil || !p.FollowUpPending {
		t.Fatalf("signal to a claimed run: %+v %v", p, err)
	}
	e.expire(c)
	again := e.mustClaim()
	mustEnd(t, e, again, session.OutcomeCompleted, "Done")
	if n := len(e.ofType(a.SessionID, session.TypeRunQueued)); n != 3 {
		t.Fatalf("requeue and follow-up were refused: %d run_queued", n)
	}

	idle := e.start("idle one")
	mustEnd(t, e, e.claimSession(idle.SessionID), session.OutcomeCompleted, "Done")
	n := e.storedLines(idle.SessionID)
	if _, err := e.signal(idle.SessionID); !errors.Is(err, queue.ErrBudget) {
		t.Fatalf("signal resuming a session past the budget: %v", err)
	}
	if e.storedLines(idle.SessionID) != n {
		t.Fatal("a refused signal was stored")
	}
	if p := e.post(idle.SessionID, "human resume"); !p.RunQueued {
		t.Fatalf("human resume %+v", p)
	}

	e.clock.Advance(24 * time.Hour)
	if _, err := e.s.StartSession(ctx, queue.StartInput{Input: queue.Input{Source: session.SourceTrigger, Trigger: "t4"}}); err != nil {
		t.Fatalf("next day: %v", err)
	}
}

func (e *env) claimSession(sid string) *queue.Claim {
	e.t.Helper()
	for range 20 {
		c := e.mustClaim()
		if c.SessionID == sid {
			return c
		}
		mustEnd(e.t, e, c, session.OutcomeCompleted, "Done")
	}
	e.t.Fatal("session never claimable")
	return nil
}

func TestDeleteSessionFreesItsSlotAndFencesItsAgent(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxConcurrentRuns = 1 })
	ctx := context.Background()
	a := e.start("a")
	b := e.start("b")
	c := e.mustClaim()
	e.heartbeat(c)
	if e.claim() != nil {
		t.Fatal("limit")
	}
	if err := e.s.DeleteSession(ctx, a.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Heartbeat(ctx, c.RunID, c.LeaseToken); !errors.Is(err, queue.ErrStaleLease) {
		t.Fatalf("heartbeat after delete: %v", err)
	}
	if e.storedLines(a.SessionID) != 0 {
		t.Fatal("transcript left")
	}
	if got := e.mustClaim(); got.SessionID != b.SessionID {
		t.Fatalf("claimed %s", got.SessionID)
	}
}

func TestLeaseOnlyHeartbeatAndAppendRenewIt(t *testing.T) {
	ctx := context.Background()
	for name, renew := range map[string]func(e *env, c *queue.Claim){
		"heartbeat": func(e *env, c *queue.Claim) { e.heartbeat(c) },
		"append": func(e *env, c *queue.Claim) {
			if _, err := e.s.Append(ctx, c.RunID, c.LeaseToken, 1, []session.Draft{agentDraft("llm_turn", 1)}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name+" renews", func(t *testing.T) {
			e := newEnv(t)
			res := e.start("x")
			c := e.mustClaim()
			e.clock.Advance(50 * time.Second)
			renew(e, c)
			e.clock.Advance(50 * time.Second)
			e.s.Sweep(ctx)
			if _, err := e.s.Held(c.RunID, c.LeaseToken); err != nil {
				t.Fatalf("lease lost despite the renewal: %v", err)
			}
			if len(e.ofType(res.SessionID, session.TypeRunQueued)) != 1 {
				t.Fatal("requeued")
			}
		})
	}
	t.Run("Held does not renew", func(t *testing.T) {
		e := newEnv(t)
		res := e.start("x")
		c := e.mustClaim()
		e.clock.Advance(50 * time.Second)
		if _, err := e.s.Held(c.RunID, c.LeaseToken); err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(20 * time.Second)
		e.s.Sweep(ctx)
		if len(e.ofType(res.SessionID, session.TypeRunQueued)) != 2 {
			t.Fatal("Held renewed the lease")
		}
	})
}

func TestRunSweepsEverySecond(t *testing.T) {
	e := newEnv(t)
	res := e.start("x")
	c := e.mustClaim()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.s.Run(ctx); close(done) }()
	e.clock.Advance(time.Duration(c.LeaseSeconds+1) * time.Second)
	waitFor(t, func() bool { return len(e.ofType(res.SessionID, session.TypeRunQueued)) == 2 })
	cancel()
	<-done
}

func TestMetrics(t *testing.T) {
	e := newEnv(t)
	e.start("a")
	e.start("b")
	if got := gaugeValue(t, e.qm.QueueDepth); got != 2 {
		t.Fatalf("queue depth %v", got)
	}
	c := e.mustClaim()
	if gaugeValue(t, e.qm.QueueDepth) != 1 || gaugeValue(t, e.qm.RunsActive) != 1 {
		t.Fatal("gauges after a claim")
	}
	mustEnd(t, e, c, session.OutcomeCompleted, "Done")
	if gaugeValue(t, e.qm.RunsActive) != 0 || counterValue(t, e.qm, "Completed", "Done") != 1 {
		t.Fatal("after the run ended")
	}
}

func TestULIDShape(t *testing.T) {
	seen := map[string]bool{}
	var prev string
	for i := range 200 {
		id := queue.NewULIDForTest(time.UnixMilli(1_700_000_000_000 + int64(i)*1000))
		if len(id) != 26 || seen[id] || id <= prev {
			t.Fatalf("id %q (prev %q)", id, prev)
		}
		for _, r := range id {
			if !containsRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", r) {
				t.Fatalf("id %q has %q", id, r)
			}
		}
		seen[id], prev = true, id
	}
}

func containsRune(s string, r rune) bool {
	for _, c := range s {
		if c == r {
			return true
		}
	}
	return false
}
