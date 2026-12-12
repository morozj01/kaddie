// Command kaddie-ui serves the Kaddie web UI: the embedded React SPA, OIDC
// sign-in, an allowlisted kube proxy, a kaddie-sessions proxy that sends
// identity assertions, and proposal preview, execute and dismiss, all as the
// viewer (ui spec §3, §14).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/kaddieorg/kaddie/pkg/ui/app"
)

const (
	exitOK        = 0
	exitFailure   = 1
	exitBadConfig = 2
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, stderr io.Writer) int {
	web, err := fs.Sub(distFS, "dist")
	if err != nil {
		fmt.Fprintln(stderr, "kaddie-ui:", err)
		return exitFailure
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	switch err := app.Run(ctx, args, web, stderr); {
	case err == nil:
		return exitOK
	case errors.Is(err, app.ErrBadConfig):
		fmt.Fprintln(stderr, "kaddie-ui:", err)
		return exitBadConfig
	default:
		fmt.Fprintln(stderr, "kaddie-ui:", err)
		return exitFailure
	}
}
