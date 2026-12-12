package grpcstore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/kaddieorg/kaddie/pkg/sessionstore"
	"github.com/kaddieorg/kaddie/pkg/sessionstore/grpcstore"
)

type failing struct{ err error }

func (f failing) Append(context.Context, sessionstore.SessionID, uint64, [][]byte) error {
	return f.err
}

func (f failing) Read(context.Context, sessionstore.SessionID, uint64) (sessionstore.LineIterator, error) {
	return nil, f.err
}
func (f failing) PutSummary(context.Context, sessionstore.SessionID, []byte) error { return f.err }
func (f failing) GetSummary(context.Context, sessionstore.SessionID) ([]byte, error) {
	return nil, f.err
}

func (f failing) ListSummaries(context.Context, sessionstore.PageRequest) (sessionstore.SummaryPage, error) {
	return sessionstore.SummaryPage{}, f.err
}
func (f failing) Delete(context.Context, sessionstore.SessionID) error { return f.err }
func (f failing) Capabilities() sessionstore.Capabilities {
	return sessionstore.Capabilities{MaxLineBytes: 7, MaxSessionBytes: 9, Immutable: true}
}

func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ks")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "s.sock")
}

func dial(t *testing.T, socket string) *grpcstore.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := grpcstore.Dial(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func serve(t *testing.T, store sessionstore.Store) *grpcstore.Client {
	t.Helper()
	socket := socketPath(t)
	if err := os.WriteFile(socket, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- grpcstore.Serve(ctx, socket, store, grpcstore.Drain{}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-stopped:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("server did not stop")
		}
	})
	c := dial(t, socket)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestSentinelErrorsSurviveTheWire(t *testing.T) {
	for _, want := range []error{
		sessionstore.ErrConflict, sessionstore.ErrLineTooLarge, sessionstore.ErrSessionTooLarge,
		sessionstore.ErrNotFound, sessionstore.ErrImmutable, sessionstore.ErrCorrupt,
	} {
		c := serve(t, failing{err: want})
		ctx := context.Background()
		calls := map[string]error{
			"Append":        c.Append(ctx, "id", 0, nil),
			"PutSummary":    c.PutSummary(ctx, "id", nil),
			"Delete":        c.Delete(ctx, "id"),
			"GetSummary":    func() error { _, err := c.GetSummary(ctx, "id"); return err }(),
			"ListSummaries": func() error { _, err := c.ListSummaries(ctx, sessionstore.PageRequest{}); return err }(),
			"Read":          nil,
		}
		for name, err := range calls {
			if name == "Read" {
				// A stream reports its error on the first Next, not at open.
				it, openErr := c.Read(ctx, "id", 0)
				if openErr != nil {
					t.Fatalf("open read: %v", openErr)
				}
				for it.Next() {
				}
				err = it.Err()
			}
			if !errors.Is(err, want) {
				t.Errorf("%s: %v, want errors.Is %v", name, err, want)
			}
		}
		for _, other := range []error{sessionstore.ErrConflict, sessionstore.ErrNotFound} {
			if !errors.Is(want, other) && errors.Is(calls["Append"], other) {
				t.Errorf("%v also matches %v", want, other)
			}
		}
	}
}

func TestCapabilitiesFetchedAtDial(t *testing.T) {
	c := serve(t, failing{})
	want := sessionstore.Capabilities{MaxLineBytes: 7, MaxSessionBytes: 9, Immutable: true}
	if got := c.Capabilities(); got != want {
		t.Fatalf("capabilities = %+v, want %+v", got, want)
	}
}

func startDraining(t *testing.T, drain grpcstore.Drain) (*grpcstore.Client, context.CancelFunc, <-chan error) {
	t.Helper()
	socket := socketPath(t)
	ctx, shutdown := context.WithCancel(context.Background())
	t.Cleanup(shutdown)
	stopped := make(chan error, 1)
	go func() { stopped <- grpcstore.Serve(ctx, socket, failing{err: sessionstore.ErrNotFound}, drain) }()
	return dial(t, socket), shutdown, stopped
}

func answered(c *grpcstore.Client) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Is(c.Delete(ctx, "id"), sessionstore.ErrNotFound)
}

func TestServeKeepsServingAConnectedClientAfterShutdownUntilItLeaves(t *testing.T) {
	idle := 200 * time.Millisecond
	c, shutdown, stopped := startDraining(t, grpcstore.Drain{Idle: idle, Deadline: time.Minute})
	shutdown()
	time.Sleep(3 * idle)
	if !answered(c) {
		t.Fatal("a connected client was refused after shutdown")
	}
	select {
	case err := <-stopped:
		t.Fatalf("Serve returned (%v) while a client was connected", err)
	default:
	}

	_ = c.Close()
	start := time.Now()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not stop after its client left")
	}
	if took := time.Since(start); took > idle+2*time.Second {
		t.Fatalf("Serve took %s to stop after its client left", took)
	}
}

// A quiet client keeps its connection, so the drain still waits for it. A
// short idle timeout stands in for grpc's default of 30 minutes.
func TestServeKeepsDrainingForAClientThatHasBeenQuiet(t *testing.T) {
	socket := socketPath(t)
	ctx, shutdown := context.WithCancel(context.Background())
	t.Cleanup(shutdown)
	stopped := make(chan error, 1)
	go func() {
		stopped <- grpcstore.Serve(ctx, socket, failing{err: sessionstore.ErrNotFound}, grpcstore.Drain{Idle: 200 * time.Millisecond, Deadline: time.Minute})
	}()
	dctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := grpcstore.DialOver(dctx, socket, grpc.WithIdleTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	time.Sleep(time.Second)
	shutdown()
	time.Sleep(time.Second)
	select {
	case err := <-stopped:
		t.Fatalf("Serve returned (%v) while a quiet client was connected", err)
	default:
	}
	if !answered(c) {
		t.Fatal("a quiet client was refused after shutdown")
	}
}

func TestServeStopsAtTheDrainDeadlineWithAClientStillConnected(t *testing.T) {
	deadline := 500 * time.Millisecond
	c, shutdown, stopped := startDraining(t, grpcstore.Drain{Idle: time.Second, Deadline: deadline})
	t.Cleanup(func() { _ = c.Close() })
	start := time.Now()
	shutdown()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not stop at its deadline")
	}
	if took := time.Since(start); took < deadline || took > deadline+2*time.Second {
		t.Fatalf("Serve stopped %s after shutdown, want about %s", took, deadline)
	}
}
