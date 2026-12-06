// Command mockllm is a test-only stand-in for the Anthropic Messages API. It
// serves a JSON script of assistant messages in order over TLS, records every
// request body, and serves the recordings back on a plain-HTTP admin port, so
// an e2e test can script a run and then assert what reached the model
// (Checkpoint 5, T29, T32, HT9, HT10). Standard library only: the image
// built from its Dockerfile carries no other code of the repository.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	script := flag.String("script", "", "initial script (JSON); empty or missing starts with no steps")
	tlsDir := flag.String("tls-dir", "/var/run/secrets/mockllm/tls", "directory with tls.crt and tls.key")
	addr := flag.String("addr", ":8443", "TLS listener of the Messages API")
	adminAddr := flag.String("admin-addr", ":8081", "plain-HTTP admin and health listener")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	var s Script
	if *script != "" {
		b, err := os.ReadFile(*script)
		if err == nil {
			s, err = parseScript(b)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "mockllm:", err)
			os.Exit(2)
		}
	}
	if err := serve(NewMock(s), *tlsDir, *addr, *adminAddr, len(s.Steps), log); err != nil {
		log.Error("mockllm stopped", "error", err.Error())
		os.Exit(1)
	}
}

func serve(mock *Mock, tlsDir, addr, adminAddr string, steps int, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	api := &http.Server{Addr: addr, Handler: mock.Handler(), ReadHeaderTimeout: 10 * time.Second}
	admin := &http.Server{Addr: adminAddr, Handler: mock.AdminHandler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 2)
	go func() {
		errc <- api.ListenAndServeTLS(filepath.Join(tlsDir, "tls.crt"), filepath.Join(tlsDir, "tls.key"))
	}()
	go func() { errc <- admin.ListenAndServe() }()
	log.Info("mockllm serving", "api", addr, "admin", adminAddr, "steps", steps)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = api.Shutdown(shutdown)
	_ = admin.Shutdown(shutdown)
	return nil
}
