package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

const updateCaseFileArgs = `{"document":{"findings":[{"text":"mid-run finding"}],"proposals":[{"name":"proposal-1","intent":"scale it"}]}}`

// firstMessage is the header and the case-file block of a request's first
// message, unfenced.
func firstMessage(t *testing.T, req llm.Request) (header, caseFile string) {
	t.Helper()
	var blocks []string
	for _, b := range req.Messages[0].Blocks {
		if b.Text != nil {
			blocks = append(blocks, *b.Text)
		}
	}
	for _, b := range blocks {
		if !strings.HasPrefix(b, "<data-") {
			continue
		}
		_, in := splitFences(t, b)
		switch {
		case strings.Contains(b, `kind="session-header"`):
			header = in[0]
		case strings.Contains(b, `kind="case-file"`):
			caseFile = b
		}
	}
	return header, caseFile
}

// TestHT27_TheRunsFirstMessageIsPinnedWhenContextIsAssembled runs a session
// that proposes, updates its case file and spends its turn budget. Every call,
// the wrap-up included, carries the header and case file context_assembled
// recorded, and the header never calls this run's own proposal lost.
func TestHT27_TheRunsFirstMessageIsPinnedWhenContextIsAssembled(t *testing.T) {
	for _, seeded := range []bool{false, true} {
		name := "no case file at the start"
		if seeded {
			name = "a case file from an earlier run"
		}
		t.Run(name, func(t *testing.T) {
			h := newMockHarness(t, func(c *Config) { c.Budgets.MaxTurns = 4 },
				mcalls("propose", 100, 10, call("p1", ToolPropose, proposeArgs)),
				mcalls("note", 100, 10, call("u1", ToolUpdateCaseFile, updateCaseFileArgs)),
				mcalls("look", 100, 10, call("r1", "list_resources", `{"kind":"Pod"}`)),
				msay("wrapped up", 100, 10),
			)
			h.proposing()
			if seeded {
				h.conn.seed(t, "run_0", Actor, session.TypeCaseFile, session.CaseFileData{Version: 1, Document: []byte(`{"findings":[{"text":"first run finding"}]}`)})
			}
			h.mustRun()

			reqs := h.mock().Requests()
			if len(reqs) != 4 {
				t.Fatalf("model requests = %d, want 4 (three turns and the wrap-up)", len(reqs))
			}
			ca := records[session.ContextAssembledData](h.conn, session.TypeContextAssembled)
			if len(ca) != 1 {
				t.Fatalf("context_assembled records = %d", len(ca))
			}
			wantVersion := 0
			if seeded {
				wantVersion = 1
			}
			if ca[0].CaseFileVersion != wantVersion {
				t.Errorf("caseFileVersion = %d, want %d", ca[0].CaseFileVersion, wantVersion)
			}
			header0, caseFile0 := firstMessage(t, reqs[0])
			for i, req := range reqs {
				header, caseFile := firstMessage(t, req)
				if got := HeaderHash(header); got != ca[0].HeaderHash {
					t.Errorf("request %d: the header hashes to %s, context_assembled recorded %s", i+1, got, ca[0].HeaderHash)
				}
				if header != header0 || caseFile != caseFile0 {
					t.Errorf("request %d: the header or case file differs from request 1", i+1)
				}
				if strings.Contains(header, "no longer in the cluster") {
					t.Errorf("request %d: the header calls a proposal of this run lost:\n%s", i+1, header)
				}
			}
			if seeded && !strings.Contains(caseFile0, `version="1"`) {
				t.Errorf("the case-file block is %q, want version 1 throughout", caseFile0)
			}
			if !seeded && caseFile0 != "" {
				t.Errorf("a case-file block appeared with no case file at assembly: %q", caseFile0)
			}
			if got := foldAll(t, h.conn.all(), "run_1").CaseFile; got == nil || got.Version != wantVersion+1 {
				t.Errorf("the run's case file = %+v, want version %d", got, wantVersion+1)
			}
		})
	}
}

// A resumed attempt writes its own context_assembled and pins its own header:
// the one it recorded matches every request the attempt makes.
func TestHT27_AResumedAttemptPinsItsOwnHeaderAndRecordsItsHash(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("proposing", 100, 10, call("p1", ToolPropose, proposeArgs)))
	h.tools.catalog = withPropose(testCatalog())
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = func(string, json.RawMessage) (api.CallResult, error) {
		res := h.acceptProposal("proposal-1")
		kill()
		return res, nil
	}
	h.killed(ctx)

	h.tools.handler = nil
	h.tools.live = h.tools.runLive
	h.reclaim(2, time.Minute,
		mcalls("look", 100, 10, call("r1", "list_resources", `{"kind":"Pod"}`)),
		msay("done", 100, 10),
	)
	h.mustRun()

	ca := records[session.ContextAssembledData](h.conn, session.TypeContextAssembled)
	if len(ca) != 2 {
		t.Fatalf("context_assembled records = %d, want one per attempt", len(ca))
	}
	reqs := h.mock().Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d", len(reqs))
	}
	for i, req := range reqs {
		header, _ := firstMessage(t, req)
		if got := HeaderHash(header); got != ca[1].HeaderHash {
			t.Errorf("request %d of attempt 2 hashes to %s, its context_assembled recorded %s", i+1, got, ca[1].HeaderHash)
		}
		if !strings.Contains(header, "proposal-1") || strings.Contains(header, "no longer in the cluster") {
			t.Errorf("request %d: the header does not show the reconciled proposal as live:\n%s", i+1, header)
		}
	}
}
