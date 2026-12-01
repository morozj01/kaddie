// Command kaddie-store-fs is the filesystem driver sidecar: it serves the
// kaddie.sessionstore.v1.Store gRPC service on a Unix socket, keeping session
// transcripts and summaries under a root directory.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/morozj01/kaddie/pkg/sessionstore/drivers/fs"
	"github.com/morozj01/kaddie/pkg/sessionstore/grpcstore"
)

func main() {
	socket := flag.String("socket", "/var/run/kaddie/store/store.sock", "Unix socket to serve on")
	root := flag.String("root", "", "directory holding the sessions")
	drainTimeout := flag.Duration("drain-timeout", 40*time.Second,
		"after SIGTERM, keep serving kaddie-sessions until it disconnects, but no longer than this; keep it under the pod's terminationGracePeriodSeconds")
	flag.Parse()
	if *root == "" {
		fmt.Fprintln(os.Stderr, "kaddie-store-fs: --root is required")
		os.Exit(2)
	}
	if err := run(*socket, *root, grpcstore.Drain{Idle: time.Second, Deadline: *drainTimeout}); err != nil {
		fmt.Fprintln(os.Stderr, "kaddie-store-fs:", err)
		os.Exit(1)
	}
}

func run(socket, root string, drain grpcstore.Drain) error {
	store, err := fs.Open(root, fs.Options{})
	if err != nil {
		return err
	}
	return grpcstore.Serve(context.Background(), socket, store, drain)
}
