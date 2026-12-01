package grpcstore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/morozj01/kaddie/pkg/sessionstore"
	"github.com/morozj01/kaddie/pkg/sessionstore/grpcstore"
)

// failing is a Store whose every call fails with err.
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

func serve(t *testing.T, store sessionstore.Store) *grpcstore.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "ks")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	if err := os.WriteFile(socket, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- grpcstore.Serve(ctx, socket, store) }()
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
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer dialCancel()
	c, err := grpcstore.Dial(dialCtx, socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestSentinelErrorsSurviveTheWire(t *testing.T) {
	for _, want := range []error{
		sessionstore.ErrConflict, sessionstore.ErrLineTooLarge, sessionstore.ErrSessionTooLarge,
		sessionstore.ErrNotFound, sessionstore.ErrImmutable,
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
