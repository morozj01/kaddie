package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/anthropic"
)

// These tests drive the mock with the production adapter, so a change to
// either side that breaks the SSE contract fails here, without a cluster.

func start(t *testing.T, s Script) (*anthropic.Provider, *Mock, *httptest.Server) {
	t.Helper()
	m := NewMock(s)
	api := httptest.NewServer(m.Handler())
	t.Cleanup(api.Close)
	admin := httptest.NewServer(m.AdminHandler())
	t.Cleanup(admin.Close)
	key := filepath.Join(t.TempDir(), "apiKey")
	if err := os.WriteFile(key, []byte("sk-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := anthropic.New(anthropic.Config{Provider: "anthropic", Endpoint: api.URL, Model: "claude-mock", CredentialsFile: key, MaxOutputTokens: 1024, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return p, m, admin
}

func user(text string) llm.Request {
	return llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: &text}}}}}
}

func TestMock_ServesScriptedStepsToTheAnthropicAdapter(t *testing.T) {
	long := strings.Repeat("diagnosis é ", 20)
	p, _, _ := start(t, Script{Steps: []Step{
		{Text: long, ToolUses: []ToolUse{
			{Name: "list_resources", Input: json.RawMessage(`{"kind": "Pod", "namespace": "shop"}`)},
			{ID: "toolu_x", Name: "get_resource", Input: json.RawMessage(`{"kind":"Pod","name":"web-é"}`)},
		}, Usage: Usage{InputTokens: 4000, OutputTokens: 77}},
		{Text: "done"},
	}})

	r1, err := p.Complete(context.Background(), user("why is web down?"))
	if err != nil {
		t.Fatal(err)
	}
	if r1.Text != long || r1.StopReason != "tool_use" || len(r1.ToolCalls) != 2 {
		t.Fatalf("step 1 = %+v", r1)
	}
	a, b := r1.ToolCalls[0], r1.ToolCalls[1]
	if a.ID != "toolu_0_0" || a.Name != "list_resources" || string(a.Arguments) != `{"kind":"Pod","namespace":"shop"}` {
		t.Errorf("call 0 = %+v (%s)", a, a.Arguments)
	}
	if b.ID != "toolu_x" || string(b.Arguments) != `{"kind":"Pod","name":"web-é"}` {
		t.Errorf("call 1 = %+v (%s)", b, b.Arguments)
	}
	if r1.Usage.InputTokens != 4000 || r1.Usage.OutputTokens != 77 {
		t.Errorf("usage = %+v", r1.Usage)
	}

	r2, err := p.Complete(context.Background(), user("again"))
	if err != nil {
		t.Fatal(err)
	}
	if r2.Text != "done" || r2.StopReason != "end_turn" || len(r2.ToolCalls) != 0 || r2.Usage.InputTokens != defaultInputTokens {
		t.Errorf("step 2 = %+v", r2)
	}
}

func TestMock_RecordsRequestsAndAnExhaustedScriptIsANonRetryableError(t *testing.T) {
	p, _, admin := start(t, Script{Steps: []Step{{Text: "only"}}})
	if _, err := p.Complete(context.Background(), user("secret-marker-1")); err != nil {
		t.Fatal(err)
	}
	_, err := p.Complete(context.Background(), user("secret-marker-2"))
	var le *llm.Error
	if err == nil || !strings.Contains(err.Error(), "script is exhausted") {
		t.Fatalf("second call: %v", err)
	}
	if !errors.As(err, &le) || le.Retryable {
		t.Errorf("exhaustion must not be retryable: %v", err)
	}

	st := adminState(t, admin.URL)
	if st.Served != 1 || st.Remaining != 0 || len(st.Requests) != 2 {
		t.Fatalf("state = served %d remaining %d requests %d", st.Served, st.Remaining, len(st.Requests))
	}
	if !st.Requests[0].HasCredential || !strings.Contains(string(st.Requests[0].Body), "secret-marker-1") || !strings.Contains(string(st.Requests[1].Body), "secret-marker-2") {
		t.Errorf("recorded = %+v", st.Requests)
	}
	if st.Requests[0].Path != "/v1/messages" {
		t.Errorf("path = %q", st.Requests[0].Path)
	}
}

func TestMock_AdminPushesAScriptAndResets(t *testing.T) {
	p, _, admin := start(t, Script{})
	put := func(body string) int {
		req, _ := http.NewRequest(http.MethodPut, admin.URL+"/admin/script", strings.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for name, bad := range map[string]string{
		"not json":       `{`,
		"unknown field":  `{"steps":[],"extra":1}`,
		"empty step":     `{"steps":[{}]}`,
		"non-object arg": `{"steps":[{"toolUses":[{"name":"x","input":[1]}]}]}`,
		"nameless tool":  `{"steps":[{"toolUses":[{"input":{}}]}]}`,
	} {
		if code := put(bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, code)
		}
	}
	if code := put(`{"steps":[{"text":"pushed"}]}`); code != http.StatusNoContent {
		t.Fatalf("push: %d", code)
	}
	if r, err := p.Complete(context.Background(), user("a")); err != nil || r.Text != "pushed" {
		t.Fatalf("after push: %+v, %v", r, err)
	}
	res, err := http.Post(admin.URL+"/admin/reset", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if st := adminState(t, admin.URL); st.Served != 0 || len(st.Requests) != 0 || st.Remaining != 1 {
		t.Errorf("after reset: %+v", st)
	}
	if r, err := p.Complete(context.Background(), user("b")); err != nil || r.Text != "pushed" {
		t.Fatalf("after reset: %+v, %v", r, err)
	}
}

func TestParseScript_IsStrict(t *testing.T) {
	if _, err := parseScript([]byte(`{"steps":[{"text":"hi"}]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := parseScript([]byte(`{"steps":[{"text":"hi","bogus":1}]}`)); err == nil {
		t.Error("an unknown field was accepted")
	}
}

func adminState(t *testing.T, base string) state {
	t.Helper()
	res, err := http.Get(base + "/admin/requests")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var st state
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestMock_DelayMsHoldsTheReplyBack(t *testing.T) {
	p, _, _ := start(t, Script{Steps: []Step{{Text: "slow", DelayMs: 300}}})
	began := time.Now()
	r, err := p.Complete(context.Background(), user("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took < 300*time.Millisecond || r.Text != "slow" {
		t.Errorf("reply %q after %s, want %q held back at least 300ms", r.Text, took, "slow")
	}
}
