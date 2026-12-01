// Package journal is the single writer of the session store (Session Store
// §11) and the owner of all per-session state: summary, chain position,
// write mutex and unsynced flag. Every change is a record first; memory
// changes only after the store confirms the append.
package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/sessionstore"
)

var (
	ErrNotFound         = errors.New("journal: session not found")
	ErrExists           = errors.New("journal: session already exists")
	ErrStoreUnavailable = errors.New("journal: store unavailable")
	ErrTooLarge         = errors.New("journal: record line over the store line limit")
	ErrSessionTooLarge  = errors.New("journal: session would exceed the store size limit")
	// ErrLostLeadership means the store saw another writer. The journal has
	// called OnConflict and refuses every later write.
	ErrLostLeadership = errors.New("journal: another writer owns the store")
)

// Mode says whether Do needs the session to exist.
type Mode int

const (
	MustExist Mode = iota
	MustCreate
)

const (
	reservedTrigger = "tri_"
	reservedUser    = "usr_"
	keyRingSize     = 64
	listPageSize    = 500
	storeTimeout    = 10 * time.Second
)

// Config configures a Journal. Zero values take the spec defaults.
type Config struct {
	Store           sessionstore.Store
	Now             func() time.Time
	AppendTimeout   time.Duration // 10 s
	SummaryInterval time.Duration // 500 ms
	// OnConflict is called once, the first time the store reports
	// ErrConflict: stop leading and exit (D11).
	OnConflict func(error)
	Metrics    *Metrics
	Logger     *slog.Logger
}

// Commit describes one durable change, passed to observers in seq order.
type Commit struct {
	Session string
	Records []session.Record
	Summary session.Summary
	Deleted bool
}

// Result is where an append landed. Replayed means the same retry key was
// already durable and nothing new was written.
type Result struct {
	FirstSeq, LastSeq uint64
	Replayed          bool
}

type pending struct {
	lines   [][]byte
	records []session.Record
	tail    session.Tail
	trial   session.Summary
	key     string
}

type entry struct {
	id string

	mu       sync.Mutex
	sum      session.Summary
	tail     session.Tail
	caughtUp bool
	stuck    bool
	gone     bool
	pending  *pending
	keys     keyRing

	sumMu    sync.Mutex
	view     session.Summary
	viewOK   bool
	dirty    bool
	flushing bool
	deleted  bool
	lastPut  time.Time

	// ver numbers each published view; owed is the version that must be
	// durable before the Do that made it returns, stored the newest written.
	ver, owed, stored uint64

	putMu sync.Mutex
}

func (e *entry) exists() bool { return e.sum.LastSeq > 0 }

// Journal holds one entry per stored session.
type Journal struct {
	cfg   Config
	store sessionstore.Store
	log   *slog.Logger

	mu        sync.Mutex
	entries   map[string]*entry
	observers []func(Commit)

	conflict sync.Once
	fenced   atomic.Bool

	flushMu sync.Mutex
	closed  bool
	flushes sync.WaitGroup
	done    chan struct{}
}

func New(cfg Config) *Journal {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.AppendTimeout <= 0 {
		cfg.AppendTimeout = storeTimeout
	}
	if cfg.SummaryInterval <= 0 {
		cfg.SummaryInterval = 500 * time.Millisecond
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Journal{cfg: cfg, store: cfg.Store, log: log, entries: map[string]*entry{}, done: make(chan struct{})}
}

// Close stops the background summary writers and waits for them. Call Flush
// first to push pending summaries.
func (j *Journal) Close() {
	j.flushMu.Lock()
	if j.closed {
		j.flushMu.Unlock()
		return
	}
	j.closed = true
	close(j.done)
	j.flushMu.Unlock()
	j.flushes.Wait()
}

// startFlush runs the summary writer for e unless the journal is closed.
func (j *Journal) startFlush(e *entry, delay time.Duration) bool {
	j.flushMu.Lock()
	defer j.flushMu.Unlock()
	if j.closed {
		return false
	}
	j.flushes.Add(1)
	go func() {
		defer j.flushes.Done()
		j.flushLoop(e, delay)
	}()
	return true
}

func isReserved(id string) bool {
	return strings.HasPrefix(id, reservedTrigger) || strings.HasPrefix(id, reservedUser)
}

// Load reads every session summary into memory (rebuild step 3). Reserved
// tri_ and usr_ documents are skipped.
func (j *Journal) Load(ctx context.Context) error {
	var token string
	for {
		var page sessionstore.SummaryPage
		err := j.timed("list_summaries", func() (err error) {
			page, err = j.store.ListSummaries(ctx, sessionstore.PageRequest{Token: token, Limit: listPageSize})
			return err
		})
		if err != nil {
			return fmt.Errorf("%w: list summaries: %w", ErrStoreUnavailable, err)
		}
		for _, it := range page.Items {
			id := string(it.ID)
			if isReserved(id) {
				continue
			}
			if err := j.load(ctx, id, it.Summary); err != nil {
				return err
			}
		}
		if page.NextToken == "" {
			return nil
		}
		token = page.NextToken
	}
}

func (j *Journal) load(ctx context.Context, id string, doc []byte) error {
	e := &entry{id: id}
	var sum session.Summary
	if err := json.Unmarshal(doc, &sum); err != nil || sum.ID != id || sum.LastSeq == 0 {
		j.log.Warn("journal: unusable summary, rebuilding from the transcript", "session", id)
		sum = session.NewSummary()
		sum.ID = id
	}
	e.sum = sum
	e.tail = session.Tail{Seq: sum.LastSeq, Hash: sum.LastHash}
	if sum.LastSeq > 0 {
		ts, err := time.Parse(time.RFC3339Nano, sum.LastActivityAt)
		if err != nil {
			j.log.Warn("journal: unusable summary timestamp, rebuilding", "session", id)
			e.sum = session.NewSummary()
			e.sum.ID = id
			e.tail = session.Tail{}
		} else {
			e.tail.TS = ts
		}
	}
	e.publishLocked(j, false)

	j.mu.Lock()
	j.entries[id] = e
	j.mu.Unlock()

	if e.sum.LastSeq == 0 {
		e.mu.Lock()
		defer e.mu.Unlock()
		return j.catchUp(ctx, e)
	}
	return nil
}

// Observe registers fn to be called after each commit, in seq order, while
// the session mutex is held. fn must not block or call back into the journal.
func (j *Journal) Observe(fn func(Commit)) {
	j.mu.Lock()
	j.observers = append(j.observers, fn)
	j.mu.Unlock()
}

func (j *Journal) notify(c Commit) {
	j.mu.Lock()
	obs := slices.Clone(j.observers)
	j.mu.Unlock()
	for _, fn := range obs {
		fn(c)
	}
}

// Snapshot returns every stored session's summary, newest first.
func (j *Journal) Snapshot() []session.Summary {
	j.mu.Lock()
	es := make([]*entry, 0, len(j.entries))
	for _, e := range j.entries {
		es = append(es, e)
	}
	j.mu.Unlock()
	out := make([]session.Summary, 0, len(es))
	for _, e := range es {
		e.sumMu.Lock()
		if e.viewOK && !e.deleted && e.view.LastSeq > 0 {
			out = append(out, cloneSummary(e.view))
		}
		e.sumMu.Unlock()
	}
	slices.SortFunc(out, func(a, b session.Summary) int {
		if c := strings.Compare(b.CreatedAt, a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (j *Journal) acquire(sid string, mode Mode) (*entry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e := j.entries[sid]
	if e == nil {
		if mode == MustExist {
			return nil, ErrNotFound
		}
		e = &entry{id: sid, sum: session.NewSummary(), caughtUp: true}
		e.sum.ID = sid
		j.entries[sid] = e
	}
	return e, nil
}

// Do runs fn with the session's write mutex held and the session resynced
// with the store and caught up. Tx is valid only inside fn.
func (j *Journal) Do(ctx context.Context, sid string, mode Mode, fn func(*Tx) error) error {
	if sid == "" || isReserved(sid) {
		return ErrNotFound
	}
	for {
		e, err := j.acquire(sid, mode)
		if err != nil {
			return err
		}
		e.mu.Lock()
		if e.gone {
			e.mu.Unlock()
			continue
		}
		err = j.prepare(ctx, e, mode)
		if err == nil {
			tx := &Tx{j: j, e: e}
			err = fn(tx)
			tx.closed = true
			if err == nil {
				err = j.storeOwedSummary(ctx, e)
			}
		}
		j.dropPhantom(e)
		e.mu.Unlock()
		return err
	}
}

func (j *Journal) prepare(ctx context.Context, e *entry, mode Mode) error {
	if e.pending != nil {
		if err := j.resync(ctx, e); err != nil {
			return err
		}
	}
	if !e.caughtUp {
		if err := j.catchUp(ctx, e); err != nil {
			return err
		}
	}
	switch {
	case mode == MustExist && !e.exists():
		return ErrNotFound
	case mode == MustCreate && e.exists():
		return ErrExists
	}
	return nil
}

func (j *Journal) dropPhantom(e *entry) {
	if e.exists() || e.pending != nil || e.gone {
		return
	}
	e.gone = true
	j.mu.Lock()
	if j.entries[e.id] == e {
		delete(j.entries, e.id)
	}
	j.mu.Unlock()
}

// Tx is a session transaction: the session mutex is held for the life of the
// fn it was passed to.
type Tx struct {
	j      *Journal
	e      *entry
	closed bool
}

func (tx *Tx) live() {
	if tx.closed {
		panic("journal: Tx used after Do returned")
	}
}

// Summary returns a copy of the session's current summary.
func (tx *Tx) Summary() session.Summary {
	tx.live()
	return cloneSummary(tx.e.sum)
}

// Result returns where the write made under key landed, if it is still
// remembered. A retry whose first attempt turned out durable finds it here.
func (tx *Tx) Result(key string) (Result, bool) {
	tx.live()
	r, ok := tx.e.keys.get(key)
	r.Replayed = true
	return r, ok
}

// Broken returns why the session refuses every write, wrapping
// session.ErrIntegrity, or nil when it accepts them.
func (tx *Tx) Broken() error {
	tx.live()
	return tx.e.broken()
}

// SetRunState overlays state on the current run (Claimed becomes Running; no
// record carries it) and queues the summary write.
func (tx *Tx) SetRunState(state session.RunState) {
	tx.live()
	e := tx.e
	if e.sum.CurrentRun == nil || e.sum.CurrentRun.State == state {
		return
	}
	e.sum.CurrentRun.State = state
	e.publishLocked(tx.j, true)
}

// Append writes drafts as one batch under retry key (empty for none). See
// §11.1. ErrStoreUnavailable means nothing was acknowledged; the session
// resyncs from the store before it accepts its next write.
func (tx *Tx) Append(ctx context.Context, key string, drafts ...session.Draft) (Result, error) {
	tx.live()
	return tx.j.appendLocked(ctx, tx.e, key, drafts)
}

// ReadFrom visits the verified records from fromSeq to the committed
// lastSeq. A chain break still visits the remaining records and is returned
// wrapping session.ErrIntegrity.
func (tx *Tx) ReadFrom(ctx context.Context, fromSeq uint64, visit func(session.Record) bool) error {
	tx.live()
	_, err := tx.j.scan(ctx, tx.e.id, fromSeq, tx.e.sum.LastSeq, func(_ uint64, r session.Record, _ []byte) bool { return visit(r) })
	return err
}

// Delete removes the session from the store and from memory.
func (tx *Tx) Delete(ctx context.Context) error {
	tx.live()
	return tx.j.deleteLocked(ctx, tx.e)
}

// Delete removes a session.
func (j *Journal) Delete(ctx context.Context, sid string) error {
	return j.Do(ctx, sid, MustExist, func(tx *Tx) error { return tx.Delete(ctx) })
}

func (j *Journal) deleteLocked(ctx context.Context, e *entry) error {
	if j.fenced.Load() {
		return ErrLostLeadership
	}
	e.sumMu.Lock()
	e.deleted = true
	e.sumMu.Unlock()
	e.putMu.Lock() // an in-flight PutSummary finishes first, and none starts after
	defer e.putMu.Unlock()

	err := j.timed("delete", func() error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
		defer cancel()
		return j.store.Delete(c, sessionstore.SessionID(e.id))
	})
	if err != nil {
		e.sumMu.Lock()
		e.deleted = false
		e.sumMu.Unlock()
		return fmt.Errorf("%w: delete: %w", ErrStoreUnavailable, err)
	}
	if e.pending != nil {
		e.pending = nil
		j.cfg.Metrics.unsynced(-1)
	}
	e.gone = true
	j.mu.Lock()
	delete(j.entries, e.id)
	j.mu.Unlock()
	j.notify(Commit{Session: e.id, Deleted: true})
	return nil
}

type keyRing struct {
	m     map[string]Result
	order []string
}

func (k *keyRing) get(key string) (Result, bool) {
	r, ok := k.m[key]
	return r, ok
}

func (k *keyRing) put(key string, r Result) {
	if key == "" {
		return
	}
	if k.m == nil {
		k.m = map[string]Result{}
	}
	if _, ok := k.m[key]; !ok {
		k.order = append(k.order, key)
		if len(k.order) > keyRingSize {
			delete(k.m, k.order[0])
			k.order = k.order[1:]
		}
	}
	k.m[key] = r
}

func cloneSummary(s session.Summary) session.Summary {
	c := s
	c.Participants = slices.Clone(s.Participants)
	c.Namespaces = slices.Clone(s.Namespaces)
	c.Objects = slices.Clone(s.Objects)
	c.Proposals = slices.Clone(s.Proposals)
	c.Counts.TriggerRunsByDay = maps.Clone(s.Counts.TriggerRunsByDay)
	if s.CurrentRun != nil {
		cr := *s.CurrentRun
		c.CurrentRun = &cr
	}
	if s.LastRun != nil {
		lr := *s.LastRun
		c.LastRun = &lr
	}
	return c
}
