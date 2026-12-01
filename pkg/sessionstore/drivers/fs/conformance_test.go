package fs_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/morozj01/kaddie/pkg/sessionstore/conformance"
	"github.com/morozj01/kaddie/pkg/sessionstore/drivers/fs"
	"github.com/morozj01/kaddie/pkg/sessionstore/grpcstore"
)

const (
	envSocket  = "KADDIE_FS_TEST_SOCKET"
	envRoot    = "KADDIE_FS_TEST_ROOT"
	envCrashAt = "KADDIE_FS_TEST_CRASH_AT"
)

// TestMain turns the test binary into the driver process when the environment
// asks for it, so the suite can kill a real process mid-append.
func TestMain(m *testing.M) {
	if socket := os.Getenv(envSocket); socket != "" {
		os.Exit(runDriver(socket, os.Getenv(envRoot), os.Getenv(envCrashAt)))
	}
	os.Exit(m.Run())
}

func runDriver(socket, root, crashAt string) int {
	opts := fs.Options{}
	if crashAt != "" {
		opts.CrashHook = func(point string) {
			if point == crashAt {
				os.Exit(137)
			}
		}
	}
	store, err := fs.Open(root, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := grpcstore.Serve(context.Background(), socket, store, grpcstore.Drain{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

type backend struct {
	dir  string
	boot atomic.Int32
}

func newBackend(t *testing.T) conformance.Backend {
	t.Helper()
	// A short path keeps the socket under the sun_path limit on every OS.
	dir, err := os.MkdirTemp("", "ks")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return &backend{dir: dir}
}

func (b *backend) Start(t *testing.T, crashAt string) conformance.Instance {
	t.Helper()
	socket := filepath.Join(b.dir, fmt.Sprintf("s%d.sock", b.boot.Add(1)))
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(),
		envSocket+"="+socket,
		envRoot+"="+filepath.Join(b.dir, "root"),
		envCrashAt+"="+crashAt,
	)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start driver: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	var once sync.Once
	return conformance.Instance{
		Socket: socket,
		Exited: exited,
		Stop: func() {
			once.Do(func() {
				_ = cmd.Process.Kill()
				<-exited
			})
		},
	}
}

var harness = conformance.Harness{
	NewBackend:  newBackend,
	CrashPoints: fs.CrashPoints,
}

func TestHT5_FilesystemDriverConformance(t *testing.T) {
	conformance.Run(t, harness)
}

func TestHT6_ConcurrentAppendsOneWins(t *testing.T) {
	conformance.RunConcurrentAppends(t, harness)
}
