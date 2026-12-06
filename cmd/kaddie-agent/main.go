// Command kaddie-agent is the harness that claims runs from kaddie-sessions,
// assembles context from the session's records, calls the LLM, executes tools
// through kaddie-tools and ends the run (harness §4, base §10.1). It accepts
// no connections but the metrics scrape, and needs no leader election:
// kaddie-sessions hands each run to one agent.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/morozj01/kaddie/pkg/agent"
	"github.com/morozj01/kaddie/pkg/agent/sessions"
	"github.com/morozj01/kaddie/pkg/version"
)

const (
	exitOK        = 0
	exitFailure   = 1
	exitBadConfig = 2
)

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, stderr io.Writer) int {
	p := defaultPaths()
	fs := flag.NewFlagSet("kaddie-agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", defaultConfigPath, "path to config.yaml")
	fs.StringVar(&p.llmKey, "llm-key-file", p.llmKey, "file holding the LLM API key")
	fs.StringVar(&p.tokenDir, "token-dir", p.tokenDir, "directory of projected tokens, one file per audience")
	fs.StringVar(&p.ca, "ca-file", p.ca, "CA certificate that verifies kaddie-sessions and kaddie-tools")
	fs.StringVar(&p.metrics, "metrics-addr", p.metrics, "address of the metrics endpoint")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return exitBadConfig
	}
	if *showVersion {
		fmt.Println(version.String("kaddie-agent"))
		return exitOK
	}

	cfg, err := loadConfig(*configPath, p)
	if err != nil {
		fmt.Fprintln(stderr, "kaddie-agent:", err)
		return exitBadConfig
	}
	if err := cfg.checkLLMCredential(); err != nil {
		fmt.Fprintln(stderr, "kaddie-agent:", err)
		return exitBadConfig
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
	if err := serve(ctx, cfg, log); err != nil {
		log.Error("kaddie-agent stopped", "error", err.Error())
		return exitFailure
	}
	return exitOK
}

func serve(ctx context.Context, cfg *Config, log *slog.Logger) error {
	provider, err := newProvider(*cfg)
	if err != nil {
		return fmt.Errorf("LLM provider %q: %w", cfg.LLM.Provider, err)
	}
	tools, err := newToolsClient(*cfg)
	if err != nil {
		return fmt.Errorf("kaddie-tools client: %w", err)
	}
	sess, err := sessions.New(sessions.Config{Endpoint: cfg.Endpoints.Sessions, TokenFile: cfg.SessionsTokenFile, CAFile: cfg.CAFile})
	if err != nil {
		return err
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	a, err := agent.New(cfg.Agent, agent.Deps{
		Provider: provider, Tools: tools, Claimer: claimer{sess},
		Log: log, Metrics: agent.NewMetrics(reg),
	})
	if err != nil {
		return err
	}

	metrics := &http.Server{Addr: cfg.MetricsAddr, Handler: metricsMux(reg), ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- metrics.ListenAndServe() }()
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = metrics.Shutdown(shutdown)
	}()

	log.Info("kaddie-agent starting", "version", version.String("kaddie-agent"), "model", provider.Model(),
		"promptVersion", a.PromptSet().Version, "promptSetHash", a.PromptSet().Hash, "transcriptLogging", cfg.Agent.TranscriptLogging)
	served := make(chan error, 1)
	go func() { served <- a.Serve(ctx) }()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("metrics endpoint: %w", err)
		}
		return nil
	case err := <-served:
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
}

func metricsMux(reg *prometheus.Registry) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	mux.HandleFunc("/livez", ok)
	mux.HandleFunc("/readyz", ok)
	return mux
}

// claimer adapts the kaddie-sessions client to the harness's Claimer.
type claimer struct{ c *sessions.Client }

func (c claimer) ClaimRun(ctx context.Context, threadID string, wait time.Duration) (*agent.Claimed, error) {
	run, err := c.c.ClaimRun(ctx, threadID, wait)
	if err != nil || run == nil {
		return nil, err
	}
	return &agent.Claimed{ClaimResponse: run.Claim, Conn: run}, nil
}
