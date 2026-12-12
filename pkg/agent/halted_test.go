package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm/mock"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

var listTwice = []mock.Step{
	mcalls("", 100, 10, call("c1", "list_resources", `{"kind":"Pod"}`), call("c2", "list_resources", `{"kind":"Pod"}`)),
	msay("must not be asked", 100, 10),
}

func haltedErr() error { return api.NewError(api.ReasonHalted, "kaddie is halted") }

func requireAbortedHalted(t *testing.T, h *harness) {
	t.Helper()
	if end := h.mustEnd(); end.Outcome != session.OutcomeAborted || end.Reason != ReasonHalted {
		t.Errorf("end = %+v, want Aborted/Halted", end)
	}
}

// TestT29_AHaltedAnswerFromAnyToolsCallEndsTheRunAbortedHalted: kaddie-tools
// answering Halted to any call, not only GET /v1/mode, ends the run
// Aborted/Halted (harness §4.7.2 step 1). Mode keeps answering Enabled, so only
// the Halted answer itself can end the run.
func TestT29_AHaltedAnswerFromAnyToolsCallEndsTheRunAbortedHalted(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(h *harness)
		steps    []mock.Step
		requests int
		// calls are the calls kaddie-tools answered before the run ended.
		calls int
	}{
		{"the mode", func(h *harness) { h.tools.modeErr = haltedErr() }, listTwice, 0, 0},
		{"the catalog", func(h *harness) { h.tools.catalogErr = haltedErr() }, listTwice, 0, 0},
		{"the session's proposals", func(h *harness) { h.tools.liveErr = haltedErr() }, listTwice, 0, 0},
		{"a tool call", func(h *harness) {
			h.tools.handler = func(string, json.RawMessage) (api.CallResult, error) { return api.CallResult{}, haltedErr() }
		}, listTwice, 1, 1},
		{"the lookup after a propose call lost its answer", func(h *harness) {
			h.tools.catalog = withPropose(testCatalog())
			h.tools.runErr = haltedErr()
			h.tools.handler = func(string, json.RawMessage) (api.CallResult, error) {
				return api.CallResult{}, errors.New("tools client: connection reset by peer")
			}
		}, []mock.Step{mcalls("", 100, 10, call("p1", ToolPropose, proposeArgs)), msay("must not be asked", 100, 10)}, 1, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newMockHarness(t, nil, tc.steps...)
			tc.setup(h)
			h.mustRun()
			requireAbortedHalted(t, h)
			if n := len(h.mock().Requests()); n != tc.requests {
				t.Errorf("the model saw %d requests, want %d", n, tc.requests)
			}
			if got := h.tools.called(); len(got) != tc.calls {
				t.Errorf("kaddie-tools answered calls %v after Halted, want %d", got, tc.calls)
			}
		})
	}
}

// A resumed attempt that is told Halted while it reads the run's proposals
// aborts the run instead of abandoning it for the next attempt.
func TestHT34_AgentPart_HaltedWhileReconcilingAtResumeAbortsTheRun(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("looking", 100, 10, call("c1", "get_resource", `{"kind":"Pod","name":"a"}`)))
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		kill()
		return api.CallResult{Tool: name, Content: "x"}, nil
	}
	h.killed(ctx)

	h.tools.handler = nil
	h.tools.runErr = haltedErr()
	h.reclaim(2, time.Minute, msay("must not be asked", 1, 1))
	h.mustRun()

	requireAbortedHalted(t, h)
	if n := len(h.mock().Requests()); n != 0 {
		t.Errorf("the model saw %d requests", n)
	}
}
