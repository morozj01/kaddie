package journal_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/morozj01/kaddie/pkg/canonicaljson"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
	"github.com/morozj01/kaddie/pkg/sessions/journal/journaltest"
	"github.com/morozj01/kaddie/pkg/sessionstore"
)

type rig struct {
	t     *testing.T
	clock *journaltest.Clock
	inner sessionstore.Store
	store *journaltest.Store
	dir   string
	j     *journal.Journal
	m     *journal.Metrics
	conf  *conflicts
}

type conflicts struct {
	mu sync.Mutex
	n  int
}

func (c *conflicts) hit(error)  { c.mu.Lock(); c.n++; c.mu.Unlock() }
func (c *conflicts) count() int { c.mu.Lock(); defer c.mu.Unlock(); return c.n }

func newRig(t *testing.T) *rig {
	t.Helper()
	inner, dir := journaltest.NewFSStore(t)
	r := &rig{t: t, clock: journaltest.NewClock(), inner: inner, store: journaltest.Wrap(inner), dir: dir, conf: &conflicts{}}
	r.j = r.newJournal(r.store)
	return r
}

func (r *rig) newJournal(s sessionstore.Store) *journal.Journal {
	r.m = journal.NewMetrics()
	j := journal.New(journal.Config{
		Store:           s,
		Now:             r.clock.Now,
		AppendTimeout:   100 * time.Millisecond,
		SummaryInterval: 20 * time.Millisecond,
		OnConflict:      r.conf.hit,
		Metrics:         r.m,
	})
	r.t.Cleanup(j.Close)
	return j
}

func draft(t *testing.T, run, actor, typ string, data any) session.Draft {
	t.Helper()
	d, err := session.NewDraft(run, actor, typ, data)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func startDrafts(t *testing.T, runID string) []session.Draft {
	t.Helper()
	return []session.Draft{
		draft(t, "", "human:ann", session.TypeSessionStarted, session.SessionStarted{Source: session.SourceHuman, RequestedBy: "ann", Title: "hello"}),
		draft(t, "", "human:ann", session.TypeMessage, session.Message{Text: "hello"}),
		draft(t, runID, "kaddie-sessions", session.TypeRunQueued, session.RunQueued{Attempt: 1, QueuedBy: session.QueuedByHuman, Reason: session.ReasonStart, InputThroughSeq: 2}),
	}
}

func (r *rig) create(sid string) {
	r.t.Helper()
	err := r.j.Do(context.Background(), sid, journal.MustCreate, func(tx *journal.Tx) error {
		_, err := tx.Append(context.Background(), "start", startDrafts(r.t, "run_1")...)
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) storedLines(sid string) int {
	r.t.Helper()
	it, err := r.inner.Read(context.Background(), sessionstore.SessionID(sid), 0)
	if err != nil {
		r.t.Fatal(err)
	}
	defer it.Close()
	n := 0
	for it.Next() {
		n++
	}
	return n
}

func (r *rig) note(sid, key, text string) (journal.Result, error) {
	var res journal.Result
	err := r.j.Do(context.Background(), sid, journal.MustExist, func(tx *journal.Tx) error {
		var err error
		res, err = tx.Append(context.Background(), key, draft(r.t, "run_1", "kaddie-agent", "llm_turn", map[string]string{"text": text}))
		return err
	})
	return res, err
}

func TestAppendBuildsTheChainAndTheSummary(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")

	var sum session.Summary
	_ = r.j.Do(context.Background(), "ses_a", journal.MustExist, func(tx *journal.Tx) error { sum = tx.Summary(); return nil })
	if sum.LastSeq != 3 || sum.CurrentRun == nil || sum.CurrentRun.State != session.RunStateQueued || sum.Title != "hello" {
		t.Fatalf("summary %+v", sum)
	}
	if got := r.storedLines("ses_a"); got != 3 {
		t.Fatalf("stored %d lines", got)
	}
	res, err := r.note("ses_a", "", "x")
	if err != nil || res.FirstSeq != 4 || res.LastSeq != 4 {
		t.Fatalf("res %+v err %v", res, err)
	}

	page, err := r.j.Read(context.Background(), "ses_a", 1, 0, 0, 0)
	if err != nil || len(page.Records) != 4 || page.More || page.Integrity != session.IntegrityOk {
		t.Fatalf("page %+v err %v", page, err)
	}
	rebuilt, err := session.Rebuild("ses_a", page.Lines)
	if err != nil || rebuilt.LastSeq != 4 || rebuilt.LastHash != page.Records[3].Hash {
		t.Fatalf("rebuild %v %+v", err, rebuilt)
	}
}

func TestModes(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.j.Do(ctx, "ses_none", journal.MustExist, func(*journal.Tx) error { return nil }); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("MustExist on unknown: %v", err)
	}
	r.create("ses_a")
	if err := r.j.Do(ctx, "ses_a", journal.MustCreate, func(*journal.Tx) error { return nil }); !errors.Is(err, journal.ErrExists) {
		t.Fatalf("MustCreate on existing: %v", err)
	}
	if err := r.j.Do(ctx, "tri_x", journal.MustCreate, func(*journal.Tx) error { return nil }); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("reserved id: %v", err)
	}
	err := r.j.Do(ctx, "ses_bad", journal.MustCreate, func(tx *journal.Tx) error {
		_, err := tx.Append(ctx, "", draft(t, "", "human:ann", session.TypeMessage, session.Message{Text: "no start"}))
		return err
	})
	if !errors.Is(err, session.ErrInvalidRecord) {
		t.Fatalf("a session must start with session_started: %v", err)
	}
	if got := len(r.j.Snapshot()); got != 1 {
		t.Fatalf("a failed create left %d sessions", got)
	}
}

func TestAppendRefusesRecordsTheFoldRefuses(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")
	err := r.j.Do(context.Background(), "ses_a", journal.MustExist, func(tx *journal.Tx) error {
		_, err := tx.Append(context.Background(), "", draft(t, "run_2", "kaddie-sessions", session.TypeRunQueued,
			session.RunQueued{Attempt: 1, QueuedBy: session.QueuedByHuman, Reason: session.ReasonMessage}))
		return err
	})
	if !errors.Is(err, session.ErrInvalidRecord) {
		t.Fatalf("second run: %v", err)
	}
	if got := r.storedLines("ses_a"); got != 3 {
		t.Fatalf("stored %d lines", got)
	}
}

func TestHS8_JournalReplaysARetryWhoseFirstAttemptWasDurable(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")
	r.store.FailAppends(journaltest.DropAfterWrite, 1)

	if _, err := r.note("ses_a", "b1", "x"); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("dropped response: %v", err)
	}
	if got := testutil.ToFloat64(r.m.Unsynced); got != 1 {
		t.Fatalf("unsynced gauge %v", got)
	}
	res, err := r.note("ses_a", "b1", "x")
	if err != nil || !res.Replayed || res.FirstSeq != 4 {
		t.Fatalf("retry %+v err %v", res, err)
	}
	if got := r.storedLines("ses_a"); got != 4 {
		t.Fatalf("stored %d lines, want the batch once", got)
	}
	if got := testutil.ToFloat64(r.m.Unsynced); got != 0 {
		t.Fatalf("unsynced gauge %v after resync", got)
	}
}

func TestStoreFailureBeforeTheWriteIsDiscardedAndTheRetryAppendsOnce(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")
	r.store.FailAppends(journaltest.Hang, 1)

	if _, err := r.note("ses_a", "b1", "x"); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("timeout: %v", err)
	}
	res, err := r.note("ses_a", "b1", "x")
	if err != nil || res.Replayed || res.FirstSeq != 4 {
		t.Fatalf("retry %+v err %v", res, err)
	}
	if got := r.storedLines("ses_a"); got != 4 {
		t.Fatalf("stored %d lines", got)
	}
}

func TestAnUnsyncedSessionResyncsBeforeAnyOtherWrite(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")
	r.store.FailAppends(journaltest.DropAfterWrite, 1)
	if _, err := r.note("ses_a", "b1", "first"); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatal(err)
	}

	res, err := r.note("ses_a", "other", "second")
	if err != nil || res.FirstSeq != 5 {
		t.Fatalf("a different write after a durable unknown one: %+v %v", res, err)
	}
	if got := r.storedLines("ses_a"); got != 5 {
		t.Fatalf("stored %d lines", got)
	}
	page, _ := r.j.Read(context.Background(), "ses_a", 1, 0, 0, 0)
	if page.Integrity != session.IntegrityOk || len(page.Records) != 5 {
		t.Fatalf("page %+v", page)
	}
}

func TestResyncThatCannotReadKeepsTheSessionUnsynced(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")
	r.store.FailAppends(journaltest.Hang, 1)
	_, _ = r.note("ses_a", "b1", "x")
	r.store.FailReads(1)
	if _, err := r.note("ses_a", "b1", "x"); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("resync read failure: %v", err)
	}
	if _, err := r.note("ses_a", "b1", "x"); err != nil {
		t.Fatalf("resync after the store came back: %v", err)
	}
	if got := r.storedLines("ses_a"); got != 4 {
		t.Fatalf("stored %d lines", got)
	}
}

func TestHS3_ConflictCallsOnConflictOnceAndStoresNothingMore(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")
	r.j.Close()
	if err := r.j.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	second := r.newJournal(journaltest.Wrap(r.inner))
	if err := second.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := second.Do(context.Background(), "ses_a", journal.MustExist, func(*journal.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := r.note("ses_a", "", "from the old leader"); err != nil {
		t.Fatal(err)
	}

	err := second.Do(context.Background(), "ses_a", journal.MustExist, func(tx *journal.Tx) error {
		_, err := tx.Append(context.Background(), "", draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]string{"text": "stale"}))
		return err
	})
	if !errors.Is(err, journal.ErrLostLeadership) || !errors.Is(err, sessionstore.ErrConflict) {
		t.Fatalf("stale writer: %v", err)
	}
	for range 3 {
		err = second.Do(context.Background(), "ses_a", journal.MustExist, func(tx *journal.Tx) error {
			_, err := tx.Append(context.Background(), "", draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]string{"text": "again"}))
			return err
		})
		if !errors.Is(err, journal.ErrLostLeadership) {
			t.Fatalf("after the conflict: %v", err)
		}
	}
	if r.conf.count() != 1 {
		t.Fatalf("OnConflict called %d times", r.conf.count())
	}
	if got := r.storedLines("ses_a"); got != 4 {
		t.Fatalf("stored %d lines, want only the first writer's", got)
	}
}

func TestInjectedConflictFencesTheJournal(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")
	r.store.FailAppends(journaltest.Conflict, 1)
	if _, err := r.note("ses_a", "", "x"); !errors.Is(err, journal.ErrLostLeadership) {
		t.Fatal(err)
	}
	if r.conf.count() != 1 {
		t.Fatalf("OnConflict %d", r.conf.count())
	}
	r.create2(t, "ses_b")
}

func TestAFencedJournalStopsWritingSummariesAndDeletingSessions(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	if err := r.j.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	r.store.FailPutSummaries(1 << 20)
	if _, err := r.note("ses_a", "", "its summary write keeps failing"); err != nil {
		t.Fatal(err)
	}
	r.store.FailAppends(journaltest.Conflict, 1)
	if _, err := r.note("ses_a", "", "fenced"); !errors.Is(err, journal.ErrLostLeadership) {
		t.Fatal(err)
	}

	time.Sleep(100 * time.Millisecond)
	settled := r.store.PutSummaryCalls()
	time.Sleep(400 * time.Millisecond)
	if n := r.store.PutSummaryCalls() - settled; n != 0 {
		t.Fatalf("%d summary writes after the journal was fenced", n)
	}
	if err := r.j.Delete(ctx, "ses_a"); !errors.Is(err, journal.ErrLostLeadership) {
		t.Fatalf("delete on a fenced journal: %v", err)
	}
	if r.storedLines("ses_a") == 0 {
		t.Fatal("a fenced journal deleted a session")
	}
}

func (r *rig) create2(t *testing.T, sid string) {
	t.Helper()
	err := r.j.Do(context.Background(), sid, journal.MustCreate, func(tx *journal.Tx) error {
		_, err := tx.Append(context.Background(), "", startDrafts(t, "run_9")...)
		return err
	})
	if !errors.Is(err, journal.ErrLostLeadership) {
		t.Fatalf("a fenced journal accepted a create: %v", err)
	}
}

func TestSizeLimitsComeFromTheStore(t *testing.T) {
	r := newRig(t)
	r.create("ses_a")
	page, _ := r.j.Read(context.Background(), "ses_a", 1, 0, 0, 0)
	used := 0
	for _, l := range page.Lines {
		used += len(l)
	}

	r.store.SetCapabilities(sessionstore.Capabilities{MaxLineBytes: 400, MaxSessionBytes: int64(used) + 500})
	long := "0123456789"
	for range 5 {
		long += long
	}
	if _, err := r.note("ses_a", "", long); !errors.Is(err, journal.ErrTooLarge) {
		t.Fatalf("long line: %v", err)
	}
	if _, err := r.note("ses_a", "", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.note("ses_a", "", "b"); !errors.Is(err, journal.ErrSessionTooLarge) {
		t.Fatalf("session over its size: %v", err)
	}
	if got := r.storedLines("ses_a"); got != 4 {
		t.Fatalf("stored %d lines", got)
	}
}

func TestLoadSkipsReservedIDsAndCatchesUpFromTheTail(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	if err := r.j.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"tri_abc", "usr_abc"} {
		if err := r.inner.PutSummary(ctx, sessionstore.SessionID(id), []byte(`{"x":1}`)); err != nil {
			t.Fatal(err)
		}
	}

	r.store.FailPutSummaries(1000)
	if _, err := r.note("ses_a", "", "lost summary 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.note("ses_a", "", "lost summary 2"); err != nil {
		t.Fatal(err)
	}

	second := r.newJournal(r.inner)
	if err := second.Load(ctx); err != nil {
		t.Fatal(err)
	}
	snap := second.Snapshot()
	if len(snap) != 1 || snap[0].ID != "ses_a" || snap[0].LastSeq != 3 {
		t.Fatalf("snapshot before catch-up: %+v", snap)
	}
	var sum session.Summary
	err := second.Do(ctx, "ses_a", journal.MustExist, func(tx *journal.Tx) error { sum = tx.Summary(); return nil })
	if err != nil || sum.LastSeq != 5 || sum.Counts.Records != 5 {
		t.Fatalf("after catch-up: %v %+v", err, sum)
	}
	got := second.Snapshot()
	if got[0].LastSeq != 5 {
		t.Fatalf("snapshot after catch-up: %+v", got)
	}
}

func TestTruncatedSummaryIsRebuiltFromTheTranscript(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	if err := r.j.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.inner.PutSummary(ctx, "ses_a", []byte(`{not json`)); err != nil {
		t.Fatal(err)
	}
	second := r.newJournal(r.inner)
	if err := second.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if snap := second.Snapshot(); len(snap) != 1 || snap[0].LastSeq != 3 || snap[0].CurrentRun == nil {
		t.Fatalf("snapshot %+v", snap)
	}
}

func TestSummaryWritesAreCoalescedAndRetried(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	r.store.FailPutSummaries(2)
	for range 30 {
		if _, err := r.note("ses_a", "", "x"); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool {
		b, err := r.inner.GetSummary(ctx, "ses_a")
		if err != nil {
			return false
		}
		return string(b) != "" && containsSeq(b, 33)
	})
	if calls := r.store.PutSummaryCalls(); calls >= 30 {
		t.Fatalf("%d summary writes for 31 appends", calls)
	}
}

func containsSeq(b []byte, seq int) bool {
	var s session.Summary
	return json.Unmarshal(b, &s) == nil && s.LastSeq == uint64(seq)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestReadPagesAreAnchoredAndAlwaysMakeProgress(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	for i := range 6 {
		if _, err := r.note("ses_a", "", string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}

	var seen []uint64
	next := uint64(1)
	for {
		page, err := r.j.Read(ctx, "ses_a", next, 0, 4, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range page.Records {
			seen = append(seen, rec.Seq)
		}
		if !page.More {
			break
		}
		next = page.NextSeq
	}
	if len(seen) != 9 || seen[0] != 1 || seen[8] != 9 {
		t.Fatalf("seen %v", seen)
	}

	page, err := r.j.Read(ctx, "ses_a", 5, 0, 0, 1)
	if err != nil || len(page.Records) != 1 || page.Records[0].Seq != 5 || !page.More || page.NextSeq != 6 {
		t.Fatalf("byte limit still returns one record: %+v %v", page, err)
	}
	past, err := r.j.Read(ctx, "ses_a", 50, 0, 0, 0)
	if err != nil || len(past.Records) != 0 || past.More {
		t.Fatalf("past the end: %+v %v", past, err)
	}
	if _, err := r.j.Read(ctx, "ses_zz", 1, 0, 0, 0); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

func TestReadStopsAtTheCommittedLastSeqWhileAnAppendIsUnconfirmed(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	r.store.FailAppends(journaltest.DropAfterWrite, 1)
	if _, err := r.note("ses_a", "", "unconfirmed"); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("append with a lost response: %v", err)
	}
	if got := r.storedLines("ses_a"); got != 4 {
		t.Fatalf("stored %d lines, want the unconfirmed one durable", got)
	}

	page, err := r.j.Read(ctx, "ses_a", 1, 0, 0, 0)
	if err != nil || len(page.Records) != 3 || page.More || page.NextSeq != 4 {
		t.Fatalf("page %+v err %v", page, err)
	}
	page, err = r.j.Read(ctx, "ses_a", 3, 0, 1, 0)
	if err != nil || len(page.Records) != 1 || page.More || page.NextSeq != 4 {
		t.Fatalf("a full page ending at the committed lastSeq says more: %+v %v", page, err)
	}
	if past, err := r.j.Read(ctx, "ses_a", 4, 0, 0, 0); err != nil || len(past.Records) != 0 || past.More {
		t.Fatalf("read from the unconfirmed seq: %+v %v", past, err)
	}

	if _, err := r.note("ses_a", "", "next"); err != nil {
		t.Fatal(err)
	}
	if page, err := r.j.Read(ctx, "ses_a", 1, 0, 0, 0); err != nil || len(page.Records) != 5 {
		t.Fatalf("after the resync commits the line: %+v %v", page, err)
	}
}

// After a break the line content is unverified, so paging must follow store
// positions: here position 4 holds a copy of seq 2.
func TestReadPagesPastADuplicatedLineByStorePosition(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	drafts := startDrafts(t, "run_1")
	for i := range 3 {
		drafts = append(drafts, draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]int{"i": i}))
	}
	_, lines, _, err := session.Seal("ses_d", session.Tail{}, r.clock.Now(), drafts)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := session.Rebuild("ses_d", lines)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.inner.Append(ctx, "ses_d", 0, [][]byte{lines[0], lines[1], lines[2], lines[1], lines[4], lines[5]}); err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(sum)
	if err := r.inner.PutSummary(ctx, "ses_d", doc); err != nil {
		t.Fatal(err)
	}
	j := r.newJournal(r.inner)
	if err := j.Load(ctx); err != nil {
		t.Fatal(err)
	}

	read := 0
	for from, pages := uint64(1), 0; ; pages++ {
		if pages > len(lines) {
			t.Fatal("paging does not reach the end")
		}
		page, err := j.Read(ctx, "ses_d", from, 0, 2, 0)
		if err != nil {
			t.Fatal(err)
		}
		if page.NextSeq != from+uint64(len(page.Records)) {
			t.Fatalf("page from %d with %d records says next %d", from, len(page.Records), page.NextSeq)
		}
		read += len(page.Records)
		if !page.More {
			break
		}
		from = page.NextSeq
	}
	if read != len(lines) {
		t.Fatalf("read %d records, want %d", read, len(lines))
	}
}

// After an append whose outcome is unknown, a second append in the same
// transaction would be sealed on the old tail; if the first landed, the store
// would report a conflict and the journal would fence itself.
func TestASecondAppendAfterAnUnknownOutcomeIsRefusedWithoutFencing(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	r.store.FailAppends(journaltest.DropAfterWrite, 1)
	err := r.j.Do(ctx, "ses_a", journal.MustExist, func(tx *journal.Tx) error {
		if _, err := tx.Append(ctx, "", draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]string{"text": "landed"})); !errors.Is(err, journal.ErrStoreUnavailable) {
			t.Fatalf("first append: %v", err)
		}
		_, err := tx.Append(ctx, "", draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]string{"text": "second"}))
		return err
	})
	if !errors.Is(err, journal.ErrStoreUnavailable) || r.conf.count() != 0 {
		t.Fatalf("second append: %v, conflicts %d", err, r.conf.count())
	}
	if res, err := r.note("ses_a", "", "after"); err != nil || res.FirstSeq != 5 {
		t.Fatalf("next transaction: %+v %v", res, err)
	}
}

func TestObserversSeeCommitsInSeqOrder(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	var seqs []uint64
	r.j.Observe(func(c journal.Commit) {
		mu.Lock()
		defer mu.Unlock()
		for _, rec := range c.Records {
			seqs = append(seqs, rec.Seq)
		}
	})
	r.create("ses_a")
	_, _ = r.note("ses_a", "", "x")
	r.store.FailAppends(journaltest.FailBeforeWrite, 1)
	_, _ = r.note("ses_a", "", "y")

	mu.Lock()
	defer mu.Unlock()
	if len(seqs) != 4 {
		t.Fatalf("seqs %v", seqs)
	}
	for i, s := range seqs {
		if s != uint64(i+1) {
			t.Fatalf("seqs %v", seqs)
		}
	}
}

func TestDeleteRemovesTheSessionAndItsSummary(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	var deleted bool
	r.j.Observe(func(c journal.Commit) { deleted = deleted || c.Deleted })
	if err := r.j.Delete(ctx, "ses_a"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := r.inner.GetSummary(ctx, "ses_a"); !errors.Is(err, sessionstore.ErrNotFound) {
		t.Fatalf("summary after delete: %v", err)
	}
	if r.storedLines("ses_a") != 0 || len(r.j.Snapshot()) != 0 || !deleted {
		t.Fatal("session still present")
	}
	if err := r.j.Delete(ctx, "ses_a"); !errors.Is(err, journal.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestIntegrityBreakMarksTheSummaryAndStillReturnsTheRecords(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()

	drafts := append(startDrafts(t, "run_1"), draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]string{"text": "original"}))
	recs, lines, _, err := session.Seal("ses_t", session.Tail{}, r.clock.Now(), drafts)
	if err != nil {
		t.Fatal(err)
	}
	good, err := session.Rebuild("ses_t", lines)
	if err != nil {
		t.Fatal(err)
	}
	tampered, err := canonicaljson.Transform([]byte(`{"v":1,"seq":2,"ts":"` + recs[1].TS + `","session":"ses_t","run":"","actor":"human:ann","type":"message","hash":"` + recs[1].Hash + `","prev":"` + recs[1].Prev + `","data":{"text":"edited after the fact"}}`))
	if err != nil {
		t.Fatal(err)
	}
	lines[1] = tampered
	if err := r.inner.Append(ctx, "ses_t", 0, lines); err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(good)
	if err := r.inner.PutSummary(ctx, "ses_t", doc); err != nil {
		t.Fatal(err)
	}

	second := r.newJournal(r.inner)
	if err := second.Load(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := second.Read(ctx, "ses_t", 1, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.Integrity != session.IntegrityFailed || len(page.Records) != 4 {
		t.Fatalf("page integrity %s records %d", page.Integrity, len(page.Records))
	}
	if got := testutil.ToFloat64(r.m.IntegrityFailures); got != 1 {
		t.Fatalf("integrity failures %v", got)
	}
	if err := second.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ := r.inner.GetSummary(ctx, "ses_t")
	var stored session.Summary
	if err := json.Unmarshal(b, &stored); err != nil || stored.Integrity != session.IntegrityFailed {
		t.Fatalf("stored summary %v %+v", err, stored)
	}
	if _, err := second.Read(ctx, "ses_t", 1, 0, 0, 0); err != nil || testutil.ToFloat64(r.m.IntegrityFailures) != 1 {
		t.Fatal("a second read counted the same failure again")
	}
}

func TestReadReportsATranscriptThatDoesNotReachTheSummaryAsIntegrityFailed(t *testing.T) {
	for name, stored := range map[string]func(lines, other [][]byte) [][]byte{
		"tail removed":         func(lines, _ [][]byte) [][]byte { return lines[:3] },
		"tail replaced intact": func(_, other [][]byte) [][]byte { return other },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx := context.Background()
			seal := func(text string) [][]byte {
				drafts := append(startDrafts(t, "run_1"), draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]string{"text": text}))
				_, lines, _, err := session.Seal("ses_t", session.Tail{}, r.clock.Now(), drafts)
				if err != nil {
					t.Fatal(err)
				}
				return lines
			}
			lines, other := seal("summarised"), seal("swapped in")
			sum, err := session.Rebuild("ses_t", lines)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.inner.Append(ctx, "ses_t", 0, stored(lines, other)); err != nil {
				t.Fatal(err)
			}
			doc, _ := json.Marshal(sum)
			if err := r.inner.PutSummary(ctx, "ses_t", doc); err != nil {
				t.Fatal(err)
			}
			j := r.newJournal(r.inner)
			if err := j.Load(ctx); err != nil {
				t.Fatal(err)
			}

			page, err := j.Read(ctx, "ses_t", 1, 0, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if page.Integrity != session.IntegrityFailed || testutil.ToFloat64(r.m.IntegrityFailures) != 1 {
				t.Fatalf("integrity %s, failures %v", page.Integrity, testutil.ToFloat64(r.m.IntegrityFailures))
			}
			if s, _ := j.Summary("ses_t"); s.Integrity != session.IntegrityFailed {
				t.Fatalf("summary integrity %s", s.Integrity)
			}
		})
	}
}

func TestChainBreakPastTheSummaryRefusesWritesToThatSession(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.create("ses_a")
	if err := r.j.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.inner.Append(ctx, "ses_a", 3, [][]byte{[]byte(`{"not":"a record"}`)}); err != nil {
		t.Fatal(err)
	}
	second := r.newJournal(r.inner)
	if err := second.Load(ctx); err != nil {
		t.Fatal(err)
	}
	err := second.Do(ctx, "ses_a", journal.MustExist, func(tx *journal.Tx) error {
		_, err := tx.Append(ctx, "", draft(t, "run_1", "kaddie-agent", "llm_turn", map[string]string{"text": "x"}))
		return err
	})
	if !errors.Is(err, session.ErrIntegrity) {
		t.Fatalf("write to a session whose tail does not verify: %v", err)
	}
	if snap := second.Snapshot(); snap[0].Integrity != session.IntegrityFailed {
		t.Fatalf("snapshot %+v", snap[0])
	}
}

func (r *rig) listed(j *journal.Journal) []string {
	r.t.Helper()
	if err := j.Load(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for _, s := range j.Snapshot() {
		ids = append(ids, s.ID)
	}
	return ids
}

func TestACreatedSessionIsListedAfterACrashRightAfterTheCreate(t *testing.T) {
	r := newRig(t)
	r.j.Close() // no background summary writer: only what Do itself made durable survives
	r.create("ses_a")

	after := r.newJournal(journaltest.OpenFS(t, r.dir))
	if ids := r.listed(after); len(ids) != 1 || ids[0] != "ses_a" {
		t.Fatalf("listed after the crash: %v", ids)
	}
}

func TestACreateWhoseFirstSummaryFailsErrsAndItsRetryConvergesToOneListedSession(t *testing.T) {
	r := newRig(t)
	r.j.Close()
	r.store.FailPutSummaries(1)
	create := func(mode journal.Mode) error {
		return r.j.Do(context.Background(), "ses_a", mode, func(tx *journal.Tx) error {
			if _, ok := tx.Result("start"); ok {
				return nil
			}
			_, err := tx.Append(context.Background(), "start", startDrafts(t, "run_1")...)
			return err
		})
	}

	if err := create(journal.MustCreate); !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("create with a failing summary write: %v", err)
	}
	if err := create(journal.MustCreate); !errors.Is(err, journal.ErrExists) {
		t.Fatalf("the session is already in memory: %v", err)
	}
	if err := create(journal.MustExist); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := r.storedLines("ses_a"); n != 3 {
		t.Fatalf("%d stored lines after the retry, want 3", n)
	}

	after := r.newJournal(journaltest.OpenFS(t, r.dir))
	if ids := r.listed(after); len(ids) != 1 || ids[0] != "ses_a" {
		t.Fatalf("listed after the crash: %v", ids)
	}
}
