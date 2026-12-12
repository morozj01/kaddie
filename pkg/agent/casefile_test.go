package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/session"
)

func TestHT28_ValidateRejectsWhatTheSchemaOfTheCaseFileForbids(t *testing.T) {
	v, err := NewCaseFileValidator(32768)
	if err != nil {
		t.Fatal(err)
	}
	bigFindings := func(n int) string {
		var items []string
		for i := range n {
			var refs []string
			for j := range 5 {
				refs = append(refs, fmt.Sprintf(`{"apiGroup":"apps","kind":"Deployment","namespace":"payments","name":"%s"}`, strings.Repeat(string(rune('a'+j)), 250)))
			}
			items = append(items, fmt.Sprintf(`{"text":"%d %s","evidence":[%s]}`, i, strings.Repeat("f", 490), strings.Join(refs, ",")))
		}
		return `{"findings":[` + strings.Join(items, ",") + `]}`
	}
	created := []string{"proposal-x7k2p"}
	tests := []struct {
		name, doc, want string
	}{
		{"an extra top-level field", `{"findings":[],"notes":"x"}`, "notes"},
		{"an extra field in a finding", `{"findings":[{"text":"a","severity":"high"}]}`, "severity"},
		{"a version the model set", `{"version":9,"findings":[]}`, "version"},
		{"a finding text over 500 characters", `{"findings":[{"text":"` + strings.Repeat("a", 501) + `"}]}`, "document/findings/0/text"},
		{"a hypothesis over 300 characters", `{"hypotheses":[{"text":"` + strings.Repeat("a", 301) + `","status":"Open"}]}`, "document/hypotheses/0/text"},
		{"an unknown hypothesis status", `{"hypotheses":[{"text":"a","status":"Maybe"}]}`, "document/hypotheses/0/status"},
		{"an intent over 200 characters", `{"proposals":[{"name":"proposal-x7k2p","intent":"` + strings.Repeat("a", 201) + `"}]}`, "document/proposals/0/intent"},
		{"more than 20 findings", `{"findings":[` + strings.TrimSuffix(strings.Repeat(`{"text":"a"},`, 21), ",") + `]}`, "document/findings"},
		{"more than 5 evidence refs", `{"findings":[{"text":"a","evidence":[` + strings.TrimSuffix(strings.Repeat(`{"kind":"Pod","name":"p"},`, 6), ",") + `]}]}`, "document/findings/0/evidence"},
		{"a proposal this session never created", `{"proposals":[{"name":"proposal-other","intent":"x"}]}`, `"proposal-other" is not a proposal this session created`},
		{"a zero-width space", "{\"openQuestions\":[\"why\u200b?\"]}", "U+200B"},
		{"a bidi override", "{\"nextSteps\":[\"run \u202egnirts\"]}", "U+202E"},
		{"a NUL escaped in the JSON", `{"findings":[{"text":"a\u0000b"}]}`, "U+0000"},
		{"a BOM", "{\"findings\":[{\"text\":\"\ufeffa\"}]}", "U+FEFF"},
		{"a document over caseFileBytes", bigFindings(20), "over the 32768 byte limit"},
		{"not an object", `[]`, "document"},
		{"not JSON", `{"findings":`, "not valid JSON"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := v.Validate(json.RawMessage(tc.doc), created)
			var rej *CaseFileRejected
			if !errors.As(err, &rej) || doc != nil {
				t.Fatalf("accepted: %v, %s", err, doc)
			}
			if !strings.Contains(strings.Join(rej.Reasons, "\n"), tc.want) {
				t.Errorf("reasons %q do not mention %q", rej.Reasons, tc.want)
			}
		})
	}
}

func TestHT28_ValidateAcceptsADocumentAndStoresItWhole(t *testing.T) {
	v, _ := NewCaseFileValidator(32768)
	doc, err := v.Validate(json.RawMessage(`{
		"nextSteps": ["check the rollout\n\tthen the pods"],
		"findings": [{"text": "api is crash looping", "evidence": [{"apiGroup": "apps", "kind": "Deployment", "namespace": "payments", "name": "api"}]}],
		"hypotheses": [{"text": "bad image", "status": "Confirmed"}],
		"proposals": [{"name": "proposal-x7k2p", "intent": "roll back"}],
		"openQuestions": ["why now?"]
	}`), []string{"proposal-x7k2p"})
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if json.Unmarshal(doc, &back) != nil || len(back) != 5 {
		t.Errorf("stored %s", doc)
	}
	if strings.ContainsAny(string(doc), "\n\t") || strings.Contains(string(doc), `": `) {
		t.Errorf("the document is not stored in canonical form: %s", doc)
	}
	if empty, err := v.Validate(json.RawMessage(`{}`), nil); err != nil || string(empty) != `{}` {
		t.Errorf("the empty document: %s, %v", empty, err)
	}
}

func TestHT28_ARejectedUpdateLeavesThePreviousVersionAndTellsTheModel(t *testing.T) {
	const good1 = `{"document":{"findings":[{"text":"FIRST-VERSION"}]}}`
	h := newMockHarness(t, nil,
		mcalls("", 100, 10, call("u1", ToolUpdateCaseFile, good1)),
		mcalls("", 100, 10, call("u2", ToolUpdateCaseFile, `{"document":{"findings":[{"text":"x","severity":"high"}]}}`)),
		mcalls("", 100, 10, call("u3", ToolUpdateCaseFile, `{"document":{"proposals":[{"name":"proposal-ghost","intent":"x"}]}}`)),
		mcalls("", 100, 10, call("u4", ToolUpdateCaseFile, "{\"document\":{\"openQuestions\":[\"a\u200bb\"]}}")),
		mcalls("", 100, 10, call("u5", ToolUpdateCaseFile, `{"document":{"findings":[{"text":"`+strings.Repeat("a", 501)+`"}]}}`)),
		mcalls("", 100, 10, call("u6", ToolUpdateCaseFile, `{"version":99,"document":{"findings":[{"text":"SECOND-VERSION"}]}}`)),
		mcalls("", 100, 10, call("u7", ToolUpdateCaseFile, `{"document":{"findings":[{"text":"SECOND-VERSION"}]}}`)),
		msay("done", 100, 10),
	)
	h.mustRun()

	cf := records[session.CaseFileData](h.conn, session.TypeCaseFile)
	if len(cf) != 2 || cf[0].Version != 1 || cf[1].Version != 2 || !strings.Contains(string(cf[1].Document), "SECOND-VERSION") {
		t.Fatalf("case_file records = %+v: rejections must write none, and the harness numbers the versions", cf)
	}
	results := map[string]session.ToolResultData{}
	for _, r := range records[session.ToolResultData](h.conn, session.TypeToolResult) {
		results[r.CallID] = r
	}
	wantReason := map[string]string{
		"u2": "severity", "u3": "proposal-ghost", "u4": "U+200B", "u5": "document/findings/0/text", "u6": "version",
	}
	for id, want := range wantReason {
		r := results[id]
		if r.Outcome == session.ToolOutcomeOk || !strings.Contains(r.Error, want) {
			t.Errorf("%s = %+v, want a rejection naming %q", id, r, want)
		}
	}
	if !strings.Contains(results["u3"].Error, "the previous version stands") {
		t.Errorf("the model is not told the previous version stands: %q", results["u3"].Error)
	}
	if r := results["u1"]; r.Outcome != session.ToolOutcomeOk || !strings.Contains(r.Content, "version 1") {
		t.Errorf("u1 = %+v", r)
	}

	// The model saw each rejection, and the next run sees only the stored version.
	reqs := h.mock().Requests()
	if _, tr := resultIn(reqs[2], "u2"); !strings.Contains(tr, "severity") {
		t.Errorf("the model was not told why u2 failed: %q", tr)
	}
	if _, in := requestTexts(reqs[3]); !strings.Contains(strings.Join(in, "\n"), "proposal-ghost") {
		t.Error("the model was not told why u3 failed")
	}
	st := foldAll(t, h.conn.all(), "run_1")
	if st.CaseFile == nil || st.CaseFile.Version != 2 || strings.Contains(string(st.CaseFile.Document), "FIRST-VERSION") {
		t.Errorf("the case file in state = %+v", st.CaseFile)
	}
}

func TestHT28_AProposalTheRunCreatedMayBeNamedInTheCaseFile(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("", 100, 10, call("u1", ToolUpdateCaseFile, `{"document":{"proposals":[{"name":"proposal-x7k2p","intent":"roll back"}]}}`)), msay("done", 1, 1))
	h.conn.seed(t, "run_0", Actor, session.TypeProposalCreated, session.ProposalCreatedData{Name: "proposal-x7k2p", UID: "u"})
	h.mustRun()
	if cf := records[session.CaseFileData](h.conn, session.TypeCaseFile); len(cf) != 1 || !strings.Contains(string(cf[0].Document), "proposal-x7k2p") {
		t.Errorf("case_file records = %+v", cf)
	}
}

func TestHT29_TheWrapUpCallCarriesOutOnlyUpdateCaseFile(t *testing.T) {
	h := newMockHarness(t, func(c *Config) { c.Budgets.MaxTurns = 2 },
		mcalls("", 100, 10, call("a", "list_resources", `{"kind":"Pod"}`)),
		mcalls("WRAPUP-SUMMARY found it.", 100, 10,
			call("w1", "list_resources", `{"kind":"Pod"}`),
			call("w2", ToolUpdateCaseFile, `{"document":{"findings":[{"text":"WRAP-FINDING"}]}}`),
			call("w3", ToolRecallRecords, `{"fromSeq":0,"toSeq":3}`),
		),
	)
	h.mustRun()

	if got := h.tools.called(); len(got) != 1 {
		t.Errorf("kaddie-tools calls = %v", got)
	}
	results := map[string]session.ToolResultData{}
	for _, r := range records[session.ToolResultData](h.conn, session.TypeToolResult) {
		results[r.CallID] = r
	}
	if results["w1"].Outcome != session.ToolOutcomeRefused || results["w3"].Outcome != session.ToolOutcomeRefused || results["w2"].Outcome != session.ToolOutcomeOk {
		t.Errorf("wrap-up results = %+v", results)
	}
	if cf := records[session.CaseFileData](h.conn, session.TypeCaseFile); len(cf) != 1 || !strings.Contains(string(cf[0].Document), "WRAP-FINDING") {
		t.Errorf("case_file records = %+v", cf)
	}
	reqs := h.mock().Requests()
	ca := records[session.ContextAssembledData](h.conn, session.TypeContextAssembled)[0]
	if len(reqs) != 2 || len(reqs[1].Tools) != len(reqs[0].Tools) {
		t.Fatalf("requests = %d", len(reqs))
	}
	for _, turn := range records[session.LLMTurn](h.conn, session.TypeLLMTurn) {
		if turn.PromptHash != ca.PromptHash {
			t.Errorf("an llm_turn's prompt hash differs from context_assembled's")
		}
	}
	if end := h.mustEnd(); end.Reason != ReasonMaxTurns || end.Summary != "WRAPUP-SUMMARY found it." {
		t.Errorf("end = %+v", end)
	}
}
