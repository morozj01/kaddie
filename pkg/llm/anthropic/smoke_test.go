//go:build anthropic_smoke

// Manual smoke test against the real API; it costs a few cents and is not run
// in CI. Run it with
//
//	ANTHROPIC_API_KEY=... go test -tags anthropic_smoke -run Smoke -v ./pkg/llm/anthropic/
//
// ANTHROPIC_SMOKE_MODEL overrides the model (default claude-opus-5-5).
package anthropic_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/anthropic"
)

func TestSmoke_ToolRoundTrip(t *testing.T) {
	key := os.Getenv("ANTHROPIC_API_KEY")
	if key == "" {
		t.Skip("ANTHROPIC_API_KEY is not set")
	}
	model := os.Getenv("ANTHROPIC_SMOKE_MODEL")
	if model == "" {
		model = "claude-opus-5-5"
	}
	keyFile := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := anthropic.New(anthropic.Config{
		Provider:        "anthropic",
		Endpoint:        "https://api.anthropic.com",
		Model:           model,
		CredentialsFile: keyFile,
		MaxOutputTokens: 4096,
		Timeout:         2 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	text := func(s string) llm.Block { return llm.Block{Text: &s} }
	req := llm.Request{
		System: []llm.TextBlock{
			{Text: "You are a test harness assistant. When asked to add numbers, call the add tool, then state the sum.", CacheBreak: true},
		},
		Tools: []llm.ToolDef{{
			Name:        "add",
			Description: "Add two integers.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"},"b":{"type":"integer"}},"required":["a","b"],"additionalProperties":false}`),
		}},
		Messages:        []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{text("Use the add tool to add 17 and 25.")}}},
		MaxOutputTokens: 4096,
	}

	first, err := llm.Complete(context.Background(), p, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("turn 1: stop=%s usage=%+v calls=%d", first.StopReason, first.Usage, len(first.ToolCalls))
	if len(first.ToolCalls) != 1 || first.ToolCalls[0].Name != "add" {
		t.Fatalf("want one add call, got %+v (text %q)", first.ToolCalls, first.Text)
	}
	call := first.ToolCalls[0]
	var args struct{ A, B int }
	if err := json.Unmarshal(call.Arguments, &args); err != nil || args.A+args.B != 42 {
		t.Fatalf("arguments %s: %v", call.Arguments, err)
	}
	if first.Usage.InputTokens == 0 || first.Usage.OutputTokens == 0 {
		t.Errorf("usage not reported: %+v", first.Usage)
	}

	req.Messages = append(req.Messages,
		llm.Message{Role: llm.RoleAssistant, Blocks: []llm.Block{{ToolUse: &call}}},
		llm.Message{Role: llm.RoleUser, Blocks: []llm.Block{{ToolResult: &llm.ToolResult{ToolUseID: call.ID, Content: "42"}}}},
	)
	second, err := llm.Complete(context.Background(), p, req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("turn 2: stop=%s usage=%+v text=%q", second.StopReason, second.Usage, second.Text)
	if !strings.Contains(second.Text, "42") {
		t.Errorf("final text %q does not state 42", second.Text)
	}
}
