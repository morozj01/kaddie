package retention_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/session/queue"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
	"github.com/morozj01/kaddie/pkg/sessions/journal/journaltest"
	"github.com/morozj01/kaddie/pkg/sessions/retention"
	"github.com/morozj01/kaddie/pkg/sessionstore"
)

const day = 24 * time.Hour

type idGen struct {
	mu sync.Mutex
	n  int
}

func (g *idGen) next(prefix string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	return prefix + "_" + string(rune('a'+g.n/26)) + string(rune('a'+g.n%26))
}

// store wraps the journaltest store and refuses or fails deletes per session,
// as an Immutable driver does before its retention date.
type store struct {
	*journaltest.Store
	mu      sync.Mutex
	failFor map[string]error
	deleted []string
	caps    *sessionstore.Capabilities
}

func (s *store) failDelete(id string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failFor == nil {
		s.failFor = map[string]error{}
	}
	if err == nil {
		delete(s.failFor, id)
		return
	}
	s.failFor[id] = err
}

func (s *store) Delete(ctx context.Context, id sessionstore.SessionID) error {
	s.mu.Lock()
	err := s.failFor[string(id)]
	if err == nil {
		s.deleted = append(s.deleted, string(id))
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.Store.Delete(ctx, id)
}

func (s *store) Capabilities() sessionstore.Capabilities {
	if s.caps != nil {
		return *s.caps
	}
	return s.Store.Capabilities()
}

func (s *store) deletes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.deleted...)
}

type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuilder) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuilder) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type notHalted struct{}

func (notHalted) Halted(context.Context) (bool, error) { return false, nil }

type world struct {
	t     testing.TB
	clock *journaltest.Clock
	store *store
	j     *journal.Journal
	s     *queue.Scheduler
	logs  *lockedBuilder
}

func newWorld(t testing.TB, mut ...func(*queue.Config)) *world {
	t.Helper()
	inner, _ := journaltest.NewFSStore(t)
	w := &world{t: t, clock: journaltest.NewClock(), store: &store{Store: journaltest.Wrap(inner)}, logs: &lockedBuilder{}}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	w.j = journal.New(journal.Config{
		Store: w.store, Now: w.clock.Now, AppendTimeout: time.Second, SummaryInterval: 10 * time.Millisecond,
		Logger: quiet, Metrics: journal.NewMetrics(),
	})
	t.Cleanup(w.j.Close)
	cfg := queue.Config{
		MaxAttempts: 3, LeaseSeconds: 60, MaxConcurrentRuns: 4, ClaimMaxWait: time.Second, DedupeWindow: 10 * time.Minute,
		Now: w.clock.Now, NewID: (&idGen{}).next, Mode: notHalted{}, Metrics: queue.NewMetrics(), Logger: quiet,
	}
	for _, m := range mut {
		m(&cfg)
	}
	w.s = queue.New(cfg, w.j)
	return w
}

func (w *world) pass(days int) *retention.Sessions {
	return &retention.Sessions{
		Source: w.j, Delete: w.s.DeleteSessionIf, Days: days, Now: w.clock.Now,
		Log: slog.New(slog.NewJSONHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
}

func (w *world) start(text string) string {
	w.t.Helper()
	res, err := w.s.StartSession(context.Background(), queue.StartInput{Input: queue.Input{Source: session.SourceHuman, User: "ann", Text: text}})
	if err != nil {
		w.t.Fatalf("start: %v", err)
	}
	return res.SessionID
}

func (w *world) post(sid, text string) {
	w.t.Helper()
	if _, err := w.s.PostInput(context.Background(), sid, queue.Input{Source: session.SourceHuman, User: "ann", Text: text}); err != nil {
		w.t.Fatalf("post: %v", err)
	}
}

func (w *world) claim() *queue.Claim {
	w.t.Helper()
	c, err := w.s.Claim(context.Background(), "", 0)
	if err != nil {
		w.t.Fatalf("claim: %v", err)
	}
	return c
}

func (w *world) has(sid string) bool {
	for _, s := range w.j.Snapshot() {
		if s.ID == sid {
			return true
		}
	}
	return false
}

func (w *world) run(p *retention.Sessions) retention.SessionResult {
	w.t.Helper()
	res, err := p.Run(context.Background())
	if err != nil {
		w.t.Fatalf("retention pass: %v", err)
	}
	return res
}

func TestHT11_RetentionUnsetNeverDeletesASession(t *testing.T) {
	w := newWorld(t)
	a, b := w.start("a"), w.start("b")
	w.clock.Advance(20 * 365 * day)

	if res := w.run(w.pass(0)); res != (retention.SessionResult{}) {
		t.Fatalf("pass with retentionDays unset did %+v", res)
	}
	if !w.has(a) || !w.has(b) || len(w.store.deletes()) != 0 {
		t.Fatalf("a session was deleted with retentionDays unset: %v", w.store.deletes())
	}
}

func TestHT11_SessionIsDeletedRetentionDaysAfterLastActivityAndNewerActivityKeepsIt(t *testing.T) {
	w := newWorld(t)
	var (
		mu    sync.Mutex
		ended []string
	)
	w.j.Observe(func(c journal.Commit) {
		if c.Deleted {
			mu.Lock()
			ended = append(ended, c.Session)
			mu.Unlock()
		}
	})
	idle, active := w.start("idle"), w.start("active")
	p := w.pass(30)

	w.clock.Advance(30*day - time.Second)
	w.post(active, "still here")
	w.clock.Advance(time.Second - 1)
	if res := w.run(p); res.Deleted != 0 {
		t.Fatalf("a session was deleted before retentionDays passed: %+v", res)
	}

	w.clock.Advance(1)
	if res := w.run(p); res.Deleted != 1 {
		t.Fatalf("at exactly retentionDays: %+v", res)
	}
	if w.has(idle) || !w.has(active) {
		t.Fatalf("idle present=%v active present=%v", w.has(idle), w.has(active))
	}
	mu.Lock()
	if len(ended) != 1 || ended[0] != idle {
		t.Fatalf("followers were told of deletions %v, want only %s", ended, idle)
	}
	mu.Unlock()
	if logs := w.logs.String(); !strings.Contains(logs, `"reason":"RetentionExpired"`) || !strings.Contains(logs, `"session":"`+idle+`"`) {
		t.Fatalf("no RetentionExpired log for %s:\n%s", idle, logs)
	}
	if _, err := w.store.GetSummary(context.Background(), sessionstore.SessionID(idle)); !errors.Is(err, sessionstore.ErrNotFound) {
		t.Fatalf("the stored summary of %s survived: %v", idle, err)
	}

	w.clock.Advance(30 * day)
	if res := w.run(p); res.Deleted != 1 || w.has(active) {
		t.Fatalf("the session was kept past its own retention: %+v", res)
	}
}

func TestHT11_RetentionAbortsARunningRunAndFreesItsSlot(t *testing.T) {
	w := newWorld(t, func(c *queue.Config) { c.MaxConcurrentRuns = 1 })
	old := w.start("old")
	c := w.claim()
	if c == nil || c.SessionID != old {
		t.Fatalf("claim: %+v", c)
	}
	d, err := session.NewDraft("", "x", "llm_turn", map[string]string{"text": "working"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Append(context.Background(), c.RunID, c.LeaseToken, 1, []session.Draft{d}); err != nil {
		t.Fatal(err)
	}

	w.clock.Advance(29 * day)
	waiting := w.start("waiting")
	if w.claim() != nil {
		t.Fatal("a second run was claimed past maxConcurrentRuns")
	}

	w.clock.Advance(2 * day)
	if res := w.run(w.pass(30)); res.Deleted != 1 {
		t.Fatalf("pass: %+v", res)
	}
	if w.has(old) {
		t.Fatal("the session with a running run was kept")
	}
	if _, err := w.s.Heartbeat(context.Background(), c.RunID, c.LeaseToken); err == nil {
		t.Fatal("the deleted session's agent can still heartbeat")
	}
	next := w.claim()
	if next == nil || next.SessionID != waiting {
		t.Fatalf("the slot was not freed for the waiting run: %+v", next)
	}
}

func TestHT11_UserStateAndTriggerDocumentsSurviveRetention(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for _, id := range []string{"usr_alice", "tri_alert"} {
		if err := w.store.PutSummary(ctx, sessionstore.SessionID(id), []byte(`{"v":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	gone := w.start("gone")
	if err := w.j.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.j.Load(ctx); err != nil {
		t.Fatal(err)
	}
	w.clock.Advance(3650 * day)

	if res := w.run(w.pass(1)); res.Deleted != 1 || w.has(gone) {
		t.Fatalf("pass: %+v", res)
	}
	for _, id := range []string{"usr_alice", "tri_alert"} {
		if _, err := w.store.GetSummary(ctx, sessionstore.SessionID(id)); err != nil {
			t.Fatalf("%s was touched by retention: %v", id, err)
		}
	}
	if got := w.store.deletes(); len(got) != 1 || got[0] != gone {
		t.Fatalf("store deletes = %v", got)
	}
}

func TestRetention_ImmutableStoreRefusalIsRetriedOnTheNextPass(t *testing.T) {
	w := newWorld(t)
	w.store.caps = &sessionstore.Capabilities{Immutable: true}
	locked, free := w.start("locked"), w.start("free")
	w.store.failDelete(locked, sessionstore.ErrImmutable)
	w.clock.Advance(40 * day)
	p := w.pass(30)

	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("a refused delete stopped the pass: %v", err)
	}
	if res.Deleted != 1 || res.Immutable != 1 || w.has(free) || !w.has(locked) {
		t.Fatalf("first pass: %+v locked=%v free=%v", res, w.has(locked), w.has(free))
	}
	if again := w.run(p); again.Immutable != 1 || again.Deleted != 0 || !w.has(locked) {
		t.Fatalf("second pass while locked: %+v", again)
	}

	w.store.failDelete(locked, nil)
	if third := w.run(p); third.Deleted != 1 || w.has(locked) {
		t.Fatalf("pass after the retention date: %+v", third)
	}
}

func TestRetention_NativeRetentionRemovesTheSessionThroughTheStoreDelete(t *testing.T) {
	w := newWorld(t)
	w.store.caps = &sessionstore.Capabilities{NativeRetention: true}
	sid := w.start("native")
	w.clock.Advance(31 * day)

	if res := w.run(w.pass(30)); res.Deleted != 1 || w.has(sid) {
		t.Fatalf("pass: %+v", res)
	}
	if got := w.store.deletes(); len(got) != 1 || got[0] != sid {
		t.Fatalf("store deletes = %v", got)
	}
	if _, err := w.store.GetSummary(context.Background(), sessionstore.SessionID(sid)); !errors.Is(err, sessionstore.ErrNotFound) {
		t.Fatalf("summary survived: %v", err)
	}
}

func TestRetention_OneFailingDeleteDoesNotStopThePass(t *testing.T) {
	w := newWorld(t)
	bad, ok := w.start("bad"), w.start("ok")
	boom := errors.New("backend down")
	w.store.failDelete(bad, boom)
	w.clock.Advance(40 * day)

	res, err := w.pass(30).Run(context.Background())
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), bad) {
		t.Fatalf("err = %v, want it to name %s and wrap the cause", err, bad)
	}
	if res.Deleted != 1 || w.has(ok) || !w.has(bad) {
		t.Fatalf("res=%+v ok present=%v bad present=%v", res, w.has(ok), w.has(bad))
	}
}

func TestRetention_ASessionDeletedMeanwhileIsNotAnError(t *testing.T) {
	w := newWorld(t)
	sid := w.start("x")
	w.clock.Advance(40 * day)
	p := w.pass(30)
	p.Delete = func(ctx context.Context, id string, cond func(session.Summary) bool) (bool, error) {
		if err := w.s.DeleteSession(ctx, id); err != nil {
			return false, err
		}
		return w.s.DeleteSessionIf(ctx, id, cond)
	}
	res, err := p.Run(context.Background())
	if err != nil || res.AlreadyGone != 1 || w.has(sid) {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

// postDuringPass is a SessionSource whose snapshot is taken just before a
// human posts to sid, as when a message lands while a long pass runs.
type postDuringPass struct {
	w   *world
	sid string
}

func (p postDuringPass) Snapshot() []session.Summary {
	snap := p.w.j.Snapshot()
	p.w.post(p.sid, "back again")
	return snap
}

func TestHT11_ActivityAfterTheSnapshotKeepsTheSession(t *testing.T) {
	w := newWorld(t)
	sid := w.start("x")
	w.clock.Advance(31 * day)
	p := w.pass(30)
	p.Source = postDuringPass{w: w, sid: sid}

	if res := w.run(p); res.Deleted != 0 || !w.has(sid) {
		t.Fatalf("a session active since the snapshot was deleted: %+v present=%v", res, w.has(sid))
	}
	if got := w.store.deletes(); len(got) != 0 {
		t.Fatalf("store deletes = %v", got)
	}
}
