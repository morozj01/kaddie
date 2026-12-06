package agent

import (
	"context"
	"encoding/json"

	"github.com/morozj01/kaddie/pkg/llm"
	"github.com/morozj01/kaddie/pkg/sessions/agentwire"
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

// MemoryEnv is what a session-memory tool may read: the state the run has
// folded so far, and the run's own session through ReadRun (records with
// seq > fromSeq). A tool can name no other session.
type MemoryEnv struct {
	State State
	Read  func(ctx context.Context, fromSeq uint64) (agentwire.ReadResponse, error)
}

// MemoryTool is a tool the agent serves itself. An error from Run reaches the
// model as the tool's error result.
type MemoryTool struct {
	Def llm.ToolDef
	Run func(ctx context.Context, env MemoryEnv, args json.RawMessage) (MemoryResult, error)
}

// SessionMemory is update_case_file and recall_records, with the caps of cfg.
func SessionMemory(cfg ContextConfig) ([]MemoryTool, error) {
	v, err := NewCaseFileValidator(cfg.CaseFileBytes)
	if err != nil {
		return nil, err
	}
	return []MemoryTool{updateCaseFile(v), recallRecords()}, nil
}
