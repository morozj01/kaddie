package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
)

type harness struct {
	t     *testing.T
	conn  *fakeConn
	tools *fakeTools
	prov  *scripted
	// llm, when set, answers instead of prov: a pkg/llm/mock provider.
	llm   llm.Provider
	runID string
	cfg   Config
	logs  *bytes.Buffer

	mu  sync.Mutex
	now time.Time

	caseFileCalls []json.RawMessage
	attempt       int
	source        session.Source
	mem           []MemoryTool
	resume        func(ctx context.Context, r *Run) error
	metrics       *Metrics
	// highRiskReason is the reason kaddie-tools reports for a proposal it
	// created flagged high risk.
	highRiskReason string
}

func (h *harness) clock() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now }

func (h *harness) advance(d time.Duration) { h.mu.Lock(); h.now = h.now.Add(d); h.mu.Unlock() }

// newHarness seeds a session started by a person's message, with run_1 queued
// and claimed, and scripts the model.
func newHarness(t *testing.T, steps ...step) *harness {
	t.Helper()
	h := &harness{t: t, now: t0, logs: &bytes.Buffer{}, attempt: 1, source: session.SourceHuman, runID: "run_1"}
	h.cfg = Config{
		Budgets: DefaultBudgets(), Context: DefaultContext(),
		LLM: LLMConfig{ContextWindowTokens: 200000, MaxOutputTokens: 32768}, HeartbeatEvery: time.Hour,
	}
	h.conn = newFakeConn("ses_1", h.clock)
	h.tools = &fakeTools{catalog: testCatalog(), mode: "Enabled"}
	h.prov = &scripted{steps: steps}
	h.conn.seed(t, "", "kaddie-sessions", session.TypeSessionStarted, session.SessionStarted{Source: session.SourceHuman, RequestedBy: "alice", Title: "t"})
	h.conn.seed(t, "", "human:alice", session.TypeMessage, session.Message{Text: "PROMPT-SENTINEL the payments api is crash looping"})
	h.conn.seed(t, "run_1", "kaddie-sessions", session.TypeRunQueued, session.RunQueued{Attempt: 1, QueuedBy: session.QueuedByHuman, Reason: session.ReasonMessage, InputThroughSeq: 2})
	h.conn.seed(t, "run_1", "kaddie-sessions", session.TypeRunClaimed, session.RunClaimed{Attempt: 1, LeaseSeconds: 60, LeaseTokenHash: "sha256:x"})
	h.mem = []MemoryTool{
		{
			Def: llm.ToolDef{Name: ToolUpdateCaseFile, Description: "Replace the case file.", InputSchema: json.RawMessage(`{"type":"object"}`)},
			Run: func(_ context.Context, _ MemoryEnv, args json.RawMessage) (MemoryResult, error) {
				h.caseFileCalls = append(h.caseFileCalls, args)
				return MemoryResult{Content: "case file updated"}, nil
			},
		},
		recallRecords(),
	}
	return h
}

func (h *harness) agent() *Agent {
	h.t.Helper()
	a, err := New(h.cfg, Deps{
		Provider: h.provider(), Tools: h.tools,
		Log:        slog.New(slog.NewJSONHandler(h.logs, nil)),
		Memory:     h.mem,
		Metrics:    h.metrics,
		Now:        h.clock,
		RetryDelay: time.Millisecond,
		Resume:     h.resume,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return a
}

func (h *harness) provider() llm.Provider {
	if h.llm != nil {
		return h.llm
	}
	return h.prov
}

func (h *harness) claimed() *Claimed {
	return &Claimed{
		ClaimResponse: agentwire.ClaimResponse{
			RunID: h.runID, SessionID: "ses_1", Attempt: h.attempt, LeaseToken: "lease", LeaseSeconds: 60,
			SessionSource: h.source, QueuedBy: session.QueuedByHuman,
		},
		Conn: h.conn,
	}
}

func (h *harness) run() error {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return h.agent().Execute(ctx, h.claimed())
}

func (h *harness) mustRun() {
	h.t.Helper()
	if err := h.run(); err != nil {
		h.t.Fatalf("Execute: %v", err)
	}
}

func (h *harness) mustEnd() agentwire.EndRequest {
	h.t.Helper()
	if h.conn.ended == nil {
		h.t.Fatal("the run was not ended")
	}
	return *h.conn.ended
}

func say(text string) step {
	return step{resp: llm.Response{Text: text, Usage: llm.Usage{InputTokens: 100, OutputTokens: 10}}}
}

func call(id, name, args string) llm.ToolUse {
	return llm.ToolUse{ID: id, Name: name, Arguments: json.RawMessage(args)}
}

func callsStep(text string, calls ...llm.ToolUse) step {
	return step{resp: llm.Response{Text: text, ToolCalls: calls, Usage: llm.Usage{InputTokens: 100, OutputTokens: 10}}}
}
