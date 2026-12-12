package queue_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

type mode struct{ halted atomic.Bool }

func (m *mode) Halted(context.Context) (bool, error) { return m.halted.Load(), nil }

type ids struct{ n atomic.Int64 }

func (g *ids) next(prefix string) string { return fmt.Sprintf("%s_%04d", prefix, g.n.Add(1)) }

type env struct {
	t         testing.TB
	clock     *journaltest.Clock
	inner     sessionstore.Store
	dir       string
	store     *journaltest.Store
	j         *journal.Journal
	s         *queue.Scheduler
	mode      *mode
	ids       *ids
	cfg       queue.Config
	conflicts *atomic.Int32
	jm        *journal.Metrics
	qm        *queue.Metrics
}

func newEnv(t testing.TB, mut ...func(*queue.Config)) *env {
	t.Helper()
	inner, dir := journaltest.NewFSStore(t)
	e := &env{
		t: t, clock: journaltest.NewClock(), inner: inner, dir: dir,
		mode: &mode{}, ids: &ids{}, conflicts: &atomic.Int32{},
	}
	e.cfg = queue.Config{
		MaxAttempts: 3, LeaseSeconds: 60, MaxConcurrentRuns: 4,
		ClaimMaxWait: 5 * time.Second, DedupeWindow: 10 * time.Minute,
		Now: e.clock.Now, NewID: e.ids.next, Mode: e.mode,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, m := range mut {
		m(&e.cfg)
	}
	e.build(inner)
	return e
}

func (e *env) build(inner sessionstore.Store) {
	e.inner = inner
	e.store = journaltest.Wrap(inner)
	e.jm, e.qm = journal.NewMetrics(), queue.NewMetrics()
	e.j = journal.New(journal.Config{
		Store: e.store, Now: e.clock.Now,
		AppendTimeout: 100 * time.Millisecond, SummaryInterval: 10 * time.Millisecond,
		OnConflict: func(error) { e.conflicts.Add(1) }, Metrics: e.jm,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	e.t.Cleanup(e.j.Close)
	cfg := e.cfg
	cfg.Metrics = e.qm
	e.s = queue.New(cfg, e.j)
}

func human(user, text string) queue.StartInput {
	return queue.StartInput{Input: queue.Input{Source: session.SourceHuman, User: user, Text: text}}
}

func (e *env) start(text string) queue.StartResult {
	e.t.Helper()
	res, err := e.s.StartSession(context.Background(), human("ann", text))
	if err != nil {
		e.t.Fatalf("start: %v", err)
	}
	return res
}

func (e *env) startTrigger(name string) queue.StartResult {
	e.t.Helper()
	res, err := e.s.StartSession(context.Background(), queue.StartInput{Input: queue.Input{
		Source: session.SourceTrigger, Trigger: name,
		Signal: json.RawMessage(`{"object":{"apiGroup":"","kind":"Pod","namespace":"web","name":"p1"}}`),
	}})
	if err != nil {
		e.t.Fatalf("start trigger: %v", err)
	}
	return res
}

func (e *env) post(sid, text string) queue.PostResult {
	e.t.Helper()
	res, err := e.s.PostInput(context.Background(), sid, queue.Input{Source: session.SourceHuman, User: "ann", Text: text})
	if err != nil {
		e.t.Fatalf("post: %v", err)
	}
	return res
}

func (e *env) signal(sid string) (queue.PostResult, error) {
	return e.s.PostInput(context.Background(), sid, queue.Input{Source: session.SourceTrigger, Trigger: "tr"})
}

func (e *env) claim() *queue.Claim {
	e.t.Helper()
	c, err := e.s.Claim(context.Background(), "", 0)
	if err != nil {
		e.t.Fatalf("claim: %v", err)
	}
	return c
}

func (e *env) mustClaim() *queue.Claim {
	e.t.Helper()
	c := e.claim()
	if c == nil {
		e.t.Fatal("nothing to claim")
	}
	return c
}

func (e *env) heartbeat(c *queue.Claim) {
	e.t.Helper()
	if _, err := e.s.Heartbeat(context.Background(), c.RunID, c.LeaseToken); err != nil {
		e.t.Fatalf("heartbeat: %v", err)
	}
}

func agentDraft(typ string, n int) session.Draft {
	d, err := session.NewDraft("", "ignored", typ, map[string]int{"n": n})
	if err != nil {
		panic(err)
	}
	return d
}

func (e *env) end(c *queue.Claim, outcome session.Outcome, reason string) error {
	return e.s.EndRun(context.Background(), c.RunID, c.LeaseToken, queue.End{Outcome: outcome, Reason: reason, Summary: "done"})
}

func (e *env) expire(c *queue.Claim) {
	e.t.Helper()
	e.clock.Advance(time.Duration(c.LeaseSeconds+1) * time.Second)
	e.s.Sweep(context.Background())
}

func (e *env) records(sid string) []session.Record {
	e.t.Helper()
	page, err := e.j.Read(context.Background(), sid, 1, 0, 0, 0)
	if err != nil {
		e.t.Fatalf("read %s: %v", sid, err)
	}
	return page.Records
}

func (e *env) ofType(sid, typ string) []session.Record {
	var out []session.Record
	for _, r := range e.records(sid) {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

func decode[T any](t testing.TB, r session.Record) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.Data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func (e *env) summary(sid string) session.Summary {
	e.t.Helper()
	for _, s := range e.j.Snapshot() {
		if s.ID == sid {
			return s
		}
	}
	e.t.Fatalf("no session %s", sid)
	return session.Summary{}
}

func (e *env) storedLines(sid string) int {
	e.t.Helper()
	it, err := e.inner.Read(context.Background(), sessionstore.SessionID(sid), 0)
	if err != nil {
		e.t.Fatal(err)
	}
	defer it.Close()
	n := 0
	for it.Next() {
		n++
	}
	return n
}

func waitFor(t testing.TB, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func sha(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func gaugeValue(t testing.TB, g prometheus.Gauge) float64 {
	t.Helper()
	return testutil.ToFloat64(g)
}

func counterValue(t testing.TB, m *queue.Metrics, outcome, reason string) float64 {
	t.Helper()
	return testutil.ToFloat64(m.Runs.WithLabelValues(outcome, reason))
}
