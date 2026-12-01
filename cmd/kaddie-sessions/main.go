// Command kaddie-sessions is the session store front end: the /v1 API for the
// agent (and, as later tasks land, for kaddie-ui), the run queue, leader
// election and the rebuild after a restart (Session Store spec).
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/morozj01/kaddie/pkg/sessions/ha"
	"github.com/morozj01/kaddie/pkg/sessions/server"
	"github.com/morozj01/kaddie/pkg/version"
)

const (
	probePort = 9090
	tlsDir    = "/var/run/secrets/kaddie/tls"
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

type flags struct {
	config      string
	leaderElect bool
	leaseName   string
}

// run is main without the exit: it returns the process exit code. A
// configuration error is 2 and names the key; a process that stops because it
// can no longer lead, or cannot start, is 1.
func run(args []string, stderr io.Writer) int {
	var f flags
	fs := flag.NewFlagSet("kaddie-sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.config, "config", "/etc/kaddie-sessions/config.yaml", "path to config.yaml")
	fs.BoolVar(&f.leaderElect, "leader-elect", false, "elect a leader on the Lease; off, the process leads unconditionally (tests)")
	fs.StringVar(&f.leaseName, "lease-name", "kaddie-sessions-leader", "name of the Lease in kaddie-system")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Println(version.String("kaddie-sessions"))
		return 0
	}

	st, err := loadSettings(f.config)
	if err != nil {
		fmt.Fprintln(stderr, "kaddie-sessions:", err)
		return 2
	}
	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				a.Key = "ts"
			}
			return a
		},
	}))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := serve(ctx, st, f, log); err != nil {
		log.Error("kaddie-sessions stopped", "error", err.Error())
		return 1
	}
	return 0
}

func serve(ctx context.Context, st *settings, f flags, log *slog.Logger) error {
	identity := "unelected"
	if f.leaderElect {
		pod, ip := os.Getenv("POD_NAME"), os.Getenv("POD_IP")
		if pod == "" || ip == "" {
			return fmt.Errorf("--leader-elect needs POD_NAME and POD_IP")
		}
		identity = ha.Identity(pod, ip)
	}
	deps, closeDeps, err := buildDeps(ctx, st, log)
	if err != nil {
		return err
	}
	defer closeDeps()
	deps.Exit = func(error) { os.Exit(1) }

	app, err := server.NewApp(server.AppConfig{
		ElectLeader: f.leaderElect, LeaseName: f.leaseName, Identity: identity,
		LeaseDuration: st.LeaseDuration, RenewDeadline: st.RenewDeadline, RetryPeriod: st.RetryPeriod,
		ClaimMaxWait: st.ClaimMaxWait, DedupeWindow: st.DedupeWindow,
		TokenReviewTTL: st.TokenReviewTTL, AccessReviewTTL: st.AccessReviewTTL,
		MaxAttempts: st.MaxAttempts, LeaseSeconds: st.LeaseSeconds,
		MaxConcurrentRuns: st.MaxConcurrentRuns, MaxTriggerRunsPerDay: st.MaxTriggerRunsPerDay, StartsPerHour: st.StartsPerHour,
		RetentionDays: st.RetentionDays, RetentionInterval: st.RetentionInterval,
		ProposalRetention: st.ProposalRetention, ProposalExpiry: st.ProposalExpiry,
		Read: st.Read,
	}, deps)
	if err != nil {
		return err
	}
	log.Info("kaddie-sessions starting", "version", version.String("kaddie-sessions"), "leaderElect", f.leaderElect, "identity", identity)
	return app.Run(ctx)
}

func listen(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("", strconv.Itoa(port)))
}

const dialTimeout = 2 * time.Minute
