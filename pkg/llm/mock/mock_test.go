package mock_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/mock"
)

func str(s string) *string { return &s }

func TestMock_RecordsFullPayloadsAsDeepCopies(t *testing.T) {
	p := mock.New("model-x", mock.Step{Response: llm.Response{Text: "a"}}, mock.Step{Response: llm.Response{Text: "b"}})
	req := llm.Request{
		System:          []llm.TextBlock{{Text: "sys", CacheBreak: true}},
		Tools:           []llm.ToolDef{{Name: "t", Description: "d", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		Messages:        []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: str("hi")}}}, {Role: llm.RoleAssistant, Blocks: []llm.Block{{ToolUse: &llm.ToolUse{ID: "1", Name: "t", Arguments: json.RawMessage(`{"a":1}`)}}}}, {Role: llm.RoleUser, Blocks: []llm.Block{{ToolResult: &llm.ToolResult{ToolUseID: "1", Content: "r", IsError: true}}}}},
		MaxOutputTokens: 77,
	}
	if _, err := p.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	// The caller reuses and edits its request after the call.
	req.System[0].Text = "changed"
	req.Tools[0].InputSchema[2] = 'X'
	*req.Messages[0].Blocks[0].Text = "changed"
	req.Messages[1].Blocks[0].ToolUse.Arguments[2] = 'X'
	req.Messages[2].Blocks[0].ToolResult.Content = "changed"
	req.Messages = append(req.Messages, llm.Message{})

	got := p.Requests()
	if len(got) != 1 {
		t.Fatalf("recorded %d requests, want 1", len(got))
	}
	if got[0].System[0].Text != "sys" || !got[0].System[0].CacheBreak ||
		string(got[0].Tools[0].InputSchema) != `{"type":"object"}` ||
		*got[0].Messages[0].Blocks[0].Text != "hi" ||
		string(got[0].Messages[1].Blocks[0].ToolUse.Arguments) != `{"a":1}` ||
		got[0].Messages[2].Blocks[0].ToolResult.Content != "r" ||
		len(got[0].Messages) != 3 || got[0].MaxOutputTokens != 77 {
		t.Fatalf("recorded request was altered by the caller: %+v", got[0])
	}

	// What a test reads back can't alter the record either.
	got[0].System[0].Text = "tampered"
	if p.Requests()[0].System[0].Text != "sys" {
		t.Error("Requests() returned shared memory")
	}
}

func TestMock_ReplaysScriptedCallsIncludingMalformedOnes(t *testing.T) {
	malformed := []llm.ToolUse{
		{ID: "toolu_1", Name: "no_such_tool", Arguments: json.RawMessage(`{"x":1}`)},
		{ID: "toolu_2", Name: "get_resource", Arguments: json.RawMessage(`{"kind":`)},
		{ID: "toolu_3", Name: "get_resource", Arguments: nil},
		{ID: "toolu_4", Name: "get_resource", Arguments: json.RawMessage(`[1,2]`)},
	}
	p := mock.New("m",
		mock.Step{Response: llm.Response{ToolCalls: malformed, StopReason: "tool_use", Usage: llm.Usage{InputTokens: 10, OutputTokens: 5}}},
		mock.Step{Err: &llm.Error{Retryable: true, Message: "overloaded"}},
		mock.Step{Response: llm.Response{Text: "done"}},
	)
	ctx := context.Background()

	r1, err := p.Complete(ctx, llm.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r1.ToolCalls, malformed) || r1.StopReason != "tool_use" || r1.Usage.InputTokens != 10 {
		t.Fatalf("response not replayed verbatim: %+v", r1)
	}
	r1.ToolCalls[1].Arguments[1] = 'Z'
	if string(malformed[1].Arguments) != `{"kind":` {
		t.Error("mutating a replayed response changed the script")
	}

	if _, err := p.Complete(ctx, llm.Request{}); !llm.IsRetryable(err) {
		t.Fatalf("step 2 err = %v, want the scripted retryable error", err)
	}
	if r3, err := p.Complete(ctx, llm.Request{}); err != nil || r3.Text != "done" {
		t.Fatalf("step 3 = %+v, %v", r3, err)
	}
	if _, err := p.Complete(ctx, llm.Request{}); !errors.Is(err, mock.ErrScriptExhausted) {
		t.Fatalf("past the script: err = %v, want ErrScriptExhausted", err)
	}
	if got := len(p.Requests()); got != 4 {
		t.Errorf("recorded %d requests, want 4 (the exhausted call too)", got)
	}
}

func TestMock_Identity(t *testing.T) {
	p := mock.New("model-x")
	if p.Name() != "mock" || p.Model() != "model-x" || p.Caps().Compaction != llm.CompactionNone {
		t.Fatalf("defaults: %s %s %+v", p.Name(), p.Model(), p.Caps())
	}
	if p.WithCaps(llm.Caps{Compaction: llm.CompactionTransparent}).Caps().Compaction != llm.CompactionTransparent {
		t.Error("WithCaps did not set caps")
	}
}
