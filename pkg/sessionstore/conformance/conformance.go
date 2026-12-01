// Package conformance is the public suite every session store driver must
// pass (harness spec 6.6). A driver's test builds a Harness and calls Run; the
// suite starts the driver, dials its Unix socket and exercises every case
// through the gRPC client, so it tests the driver as kaddie-sessions uses it.
package conformance

import (
	"context"
	"testing"
	"time"

	"github.com/morozj01/kaddie/pkg/sessionstore"
	"github.com/morozj01/kaddie/pkg/sessionstore/grpcstore"
)

// Harness lets the suite start and crash the driver under test.
type Harness struct {
	// NewBackend returns an empty backend: the storage a driver keeps its data
	// in (a directory, a bucket, a database) that survives driver restarts.
	NewBackend func(t *testing.T) Backend
	// CrashPoints names the points at which the driver can be killed during an
	// Append, as Backend.Start understands them. The atomicity case runs once
	// per point. A driver must offer at least one.
	CrashPoints []string
}

// Backend is the storage of one test. Every Start serves the same data.
type Backend interface {
	// Start launches the driver against the backend and returns without
	// waiting for it to listen; the suite waits when it dials. A crashAt of ""
	// runs the driver normally. Otherwise the driver kills itself the first
	// time an Append reaches that crash point, which must be real process
	// death: no deferred cleanup, no reply to the caller.
	Start(t *testing.T, crashAt string) Instance
}

// Instance is one running driver.
type Instance struct {
	// Socket is the Unix socket the driver serves the Store service on.
	Socket string
	// Exited is closed when the driver process has exited.
	Exited <-chan struct{}
	// Stop kills the driver and waits for it. It leaves the backend's data in
	// place and may be called more than once.
	Stop func()
}

type testCase struct {
	name string
	run  func(*testing.T, Harness)
}

var cases = []testCase{
	{"AtomicAppendUnderCrash", atomicAppendUnderCrash},
	{"ConcurrentAppendsOneWins", RunConcurrentAppends},
	{"OrderedCompleteReadsWhileAppending", orderedCompleteReads},
	{"SizeLimits", sizeLimits},
	{"DeleteSemantics", deleteSemantics},
	{"Summaries", summaries},
	{"ConflictOnWrongExpectedSeq", conflictOnWrongExpectedSeq},
	{"OpaqueIDsAndLines", opaqueIDsAndLines},
	{"LargeSession", largeSession},
}

// Run runs every case of the suite against the driver h describes.
func Run(t *testing.T, h Harness) {
	t.Helper()
	if h.NewBackend == nil || len(h.CrashPoints) == 0 {
		t.Fatal("conformance: Harness needs NewBackend and at least one crash point")
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.run(t, h) })
	}
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	return t.Context()
}

func dial(t *testing.T, inst Instance) *grpcstore.Client {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := grpcstore.Dial(c, inst.Socket)
	if err != nil {
		t.Fatalf("dial driver: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// fresh starts a driver on an empty backend and returns a connected client.
func fresh(t *testing.T, h Harness) *grpcstore.Client {
	t.Helper()
	inst := h.NewBackend(t).Start(t, "")
	t.Cleanup(inst.Stop)
	return dial(t, inst)
}

func appendLines(t *testing.T, s sessionstore.Store, id sessionstore.SessionID, expected uint64, lines ...[]byte) {
	t.Helper()
	if err := s.Append(ctx(t), id, expected, lines); err != nil {
		t.Fatalf("append %d line(s) to %q at %d: %v", len(lines), id, expected, err)
	}
}

func readAll(t *testing.T, s sessionstore.Store, id sessionstore.SessionID, from uint64) [][]byte {
	t.Helper()
	out, err := readAllErr(ctx(t), s, id, from)
	if err != nil {
		t.Fatalf("read %q from %d: %v", id, from, err)
	}
	return out
}

// readAllErr is readAll for goroutines other than the test's.
func readAllErr(c context.Context, s sessionstore.Store, id sessionstore.SessionID, from uint64) ([][]byte, error) {
	var out [][]byte
	err := forEachLine(c, s, id, from, func(_ uint64, line []byte) error {
		out = append(out, append([]byte(nil), line...))
		return nil
	})
	return out, err
}

// forEachLine calls fn with each line after from and its seq, and stops at the
// first error.
func forEachLine(c context.Context, s sessionstore.Store, id sessionstore.SessionID, from uint64, fn func(seq uint64, line []byte) error) error {
	it, err := s.Read(c, id, from)
	if err != nil {
		return err
	}
	defer it.Close()
	seq := from
	for it.Next() {
		seq++
		if err := fn(seq, it.Line()); err != nil {
			return err
		}
	}
	return it.Err()
}

// gen is a deterministic byte stream, so a line of any size can be recomputed
// instead of stored.
type gen uint64

func (g *gen) next() uint64 {
	*g += 0x9e3779b97f4a7c15
	z := uint64(*g)
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// makeLine returns size bytes that depend only on (id, seq, size). The bytes
// are arbitrary, not JSON: drivers must not care.
func makeLine(id sessionstore.SessionID, seq uint64, size int) []byte {
	g := gen(seq * 0x100000001b3)
	for _, b := range []byte(id) {
		g = gen(uint64(g)*0x100000001b3 ^ uint64(b))
	}
	out := make([]byte, size)
	for i := 0; i < size; i += 8 {
		v := g.next()
		for j := 0; j < 8 && i+j < size; j++ {
			out[i+j] = byte(v >> (8 * j))
		}
	}
	return out
}
