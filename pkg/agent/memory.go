package agent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/morozj01/kaddie/pkg/llm"
)

// Session-memory tool names (harness §4.6). They run inside the agent; every
// other tool is served by kaddie-tools.
const (
	ToolUpdateCaseFile = "update_case_file"
	ToolRecallRecords  = "recall_records"
)

// Rec is a record the agent appends: a type and its typed data.
type Rec struct {
	Type string
	Data any
}

// MemoryResult is what a session-memory tool returns: the content for the
// model, and records to append ahead of the tool_result (a case_file record).
type MemoryResult struct {
	Content string
	Records []Rec
}

// MemoryTool is a tool the agent serves itself. Run gets the state the run
// has folded so far.
type MemoryTool struct {
	Def llm.ToolDef
	Run func(ctx context.Context, st State, args json.RawMessage) (MemoryResult, error)
}

var errNotImplemented = errors.New("this tool is not available yet")

// PlaceholderMemory declares update_case_file and recall_records with a no-op
// error for a body. The case file and recall arrive with T5.6; the wrap-up
// call already routes update_case_file through this hook.
func PlaceholderMemory() []MemoryTool {
	unavailable := func(context.Context, State, json.RawMessage) (MemoryResult, error) {
		return MemoryResult{}, errNotImplemented
	}
	return []MemoryTool{
		{
			Def: llm.ToolDef{
				Name:        ToolUpdateCaseFile,
				Description: "Replace the session's structured case file with the document given.",
				InputSchema: json.RawMessage(`{"type":"object"}`),
			},
			Run: unavailable,
		},
		{
			Def: llm.ToolDef{
				Name:        ToolRecallRecords,
				Description: "Return the session's own records between two sequence numbers.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"fromSeq":{"type":"integer","minimum":0},"toSeq":{"type":"integer","minimum":0}},"required":["fromSeq","toSeq"]}`),
			},
			Run: unavailable,
		},
	}
}
