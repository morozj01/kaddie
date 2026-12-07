package startup

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestUT31_GateStaysClosedUntilEveryCheckPassesThenStaysOpen(t *testing.T) {
	var logs bytes.Buffer
	g := NewGate(slog.New(slog.NewJSONHandler(&logs, nil)))
	healthy := false
	g.Add(
		Check{Name: "always", Fix: "n/a", Run: func(context.Context) error { return nil }},
		Check{Name: "flaky", Fix: "make it healthy", Run: func(context.Context) error {
			if healthy {
				return nil
			}
			return errors.New("not healthy")
		}},
	)
	if err := g.Ready(context.Background()); err == nil || !strings.Contains(err.Error(), "flaky") || strings.Contains(err.Error(), "always") {
		t.Fatalf("Ready = %v, want an error naming only the failed check", err)
	}
	if !strings.Contains(logs.String(), `"check":"flaky"`) || !strings.Contains(logs.String(), `"fix":"make it healthy"`) {
		t.Errorf("the failure is not logged with its fix:\n%s", logs.String())
	}
	healthy = true
	if err := g.Ready(context.Background()); err != nil {
		t.Fatalf("Ready = %v with every check passing", err)
	}
	healthy = false
	if err := g.Ready(context.Background()); err != nil {
		t.Errorf("Ready = %v after a later failure, want nil", err)
	}
}

func TestUT31_GateLogsAnUnchangedFailureOncePerMinute(t *testing.T) {
	var logs bytes.Buffer
	g := NewGate(slog.New(slog.NewJSONHandler(&logs, nil)))
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }
	problem := "first problem"
	g.Add(Check{Name: "c", Fix: "f", Run: func(context.Context) error { return errors.New(problem) }})
	lines := func() int { return strings.Count(logs.String(), "startup check failed") }

	for range 5 {
		_ = g.Ready(context.Background())
	}
	if lines() != 1 {
		t.Errorf("%d lines for five identical failures, want 1", lines())
	}
	problem = "a different problem"
	_ = g.Ready(context.Background())
	if lines() != 2 {
		t.Errorf("a changed problem was not logged: %d lines", lines())
	}
	now = now.Add(unchangedRelogInterval + time.Second)
	_ = g.Ready(context.Background())
	if lines() != 3 {
		t.Errorf("a failure that persists for a minute was not logged again: %d lines", lines())
	}
}

func TestUT31_AGateWithoutChecksIsReady(t *testing.T) {
	if err := NewGate(slog.New(slog.DiscardHandler)).Ready(context.Background()); err != nil {
		t.Errorf("Ready = %v", err)
	}
}

func TestUT31_AProbeThatGivesUpDoesNotCancelTheChecks(t *testing.T) {
	g := NewGate(slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)))
	runs := 0
	g.Add(Check{Name: "slow", Fix: "n/a", Run: func(ctx context.Context) error {
		runs++
		select {
		case <-time.After(50 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}})
	probe, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	if err := g.Ready(probe); err != nil {
		t.Fatalf("Ready = %v, want the slow check to finish after the probe gave up", err)
	}
	if err := g.Ready(context.Background()); err != nil || runs != 1 {
		t.Errorf("Ready = %v after %d runs, want an open gate after one run", err, runs)
	}
}
