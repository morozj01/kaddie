// Package journaltest holds the test doubles shared by the journal and queue
// tests: a controllable clock, a real filesystem store on a temp dir, and a
// store wrapper that injects the failures Session Store §11.1 describes.
package journaltest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/sessionstore"
	"github.com/kaddieorg/kaddie/pkg/sessionstore/drivers/fs"
)

// Clock is a clock tests advance by hand.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

func NewClock() *Clock { return &Clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)} }

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// NewFSStore opens the filesystem driver on a fresh temp dir.
func NewFSStore(t testing.TB) (sessionstore.Store, string) {
	t.Helper()
	dir := t.TempDir()
	return OpenFS(t, dir), dir
}

// OpenFS opens the filesystem driver on dir, so a test can reopen the same
// directory as a restarted process would.
func OpenFS(t testing.TB, dir string) sessionstore.Store {
	t.Helper()
	s, err := fs.Open(dir, fs.Options{})
	if err != nil {
		t.Fatalf("open fs store: %v", err)
	}
	return s
}

// Fault is a way an Append goes wrong.
type Fault int

const (
	// FailBeforeWrite returns an error and stores nothing.
	FailBeforeWrite Fault = iota + 1
	// DropAfterWrite stores the lines durably, then hangs until the call's
	// context ends: a response lost after the write.
	DropAfterWrite
	// Hang stores nothing and hangs until the call's context ends.
	Hang
	// Conflict returns sessionstore.ErrConflict and stores nothing.
	Conflict
)

var ErrInjected = errors.New("journaltest: injected store failure")

// Store wraps a Store and fails calls on demand.
type Store struct {
	sessionstore.Store

	mu      sync.Mutex
	appends []Fault
	puts    int
	reads   int
	readAt  []uint64
	nAppend int
	nPut    int
	caps    *sessionstore.Capabilities
}

func Wrap(s sessionstore.Store) *Store { return &Store{Store: s} }

// FailAppends makes the next n Append calls fail with f.
func (s *Store) FailAppends(f Fault, n int) {
	s.mu.Lock()
	for range n {
		s.appends = append(s.appends, f)
	}
	s.mu.Unlock()
}

// FailPutSummaries makes the next n PutSummary calls fail.
func (s *Store) FailPutSummaries(n int) {
	s.mu.Lock()
	s.puts += n
	s.mu.Unlock()
}

// HealPutSummaries drops the PutSummary failures still pending.
func (s *Store) HealPutSummaries() {
	s.mu.Lock()
	s.puts = 0
	s.mu.Unlock()
}

// FailReads makes the next n Read calls fail.
func (s *Store) FailReads(n int) {
	s.mu.Lock()
	s.reads += n
	s.mu.Unlock()
}

// SetCapabilities overrides what the store reports, to test size limits.
func (s *Store) SetCapabilities(c sessionstore.Capabilities) {
	s.mu.Lock()
	s.caps = &c
	s.mu.Unlock()
}

func (s *Store) Capabilities() sessionstore.Capabilities {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.caps != nil {
		return *s.caps
	}
	return s.Store.Capabilities()
}

// PutSummaryCalls counts PutSummary calls, failed ones included.
func (s *Store) PutSummaryCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nPut
}

// AppendCalls counts Append calls, failed ones included.
func (s *Store) AppendCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nAppend
}

func (s *Store) Append(ctx context.Context, id sessionstore.SessionID, expectedSeq uint64, lines [][]byte) error {
	s.mu.Lock()
	s.nAppend++
	var f Fault
	if len(s.appends) > 0 {
		f, s.appends = s.appends[0], s.appends[1:]
	}
	s.mu.Unlock()
	switch f {
	case FailBeforeWrite:
		return ErrInjected
	case Conflict:
		return sessionstore.ErrConflict
	case Hang:
		<-ctx.Done()
		return ctx.Err()
	case DropAfterWrite:
		if err := s.Store.Append(context.WithoutCancel(ctx), id, expectedSeq, lines); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Store.Append(ctx, id, expectedSeq, lines)
}

func (s *Store) PutSummary(ctx context.Context, id sessionstore.SessionID, summary []byte) error {
	s.mu.Lock()
	s.nPut++
	fail := s.puts > 0
	if fail {
		s.puts--
	}
	s.mu.Unlock()
	if fail {
		return ErrInjected
	}
	return s.Store.PutSummary(ctx, id, summary)
}

func (s *Store) Read(ctx context.Context, id sessionstore.SessionID, fromSeq uint64) (sessionstore.LineIterator, error) {
	s.mu.Lock()
	s.readAt = append(s.readAt, fromSeq)
	fail := s.reads > 0
	if fail {
		s.reads--
	}
	s.mu.Unlock()
	if fail {
		return nil, ErrInjected
	}
	return s.Store.Read(ctx, id, fromSeq)
}

// ReadFromSeqs lists the fromSeq of every Read call so far, failed ones
// included.
func (s *Store) ReadFromSeqs() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.readAt)
}
