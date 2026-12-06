// Package llm is the provider-agnostic interface between kaddie-agent and a
// language model (base §13, harness §4.8). The agent calls Complete, never a
// Provider directly, so the interface's own rules hold for every adapter.
package llm

import "encoding/json"

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// TextBlock is one block of the system prompt. CacheBreak marks the last block
// of the static prefix (harness §4.8.2), where an adapter that supports prompt
// caching places its breakpoint.
type TextBlock struct {
	Text       string
	CacheBreak bool
}

type ToolDef struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

type ToolUse struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

type ToolResult struct {
	ToolUseID string
	Content   string
	IsError   bool
}

// Block is one content block of a message. Exactly one field is set.
type Block struct {
	Text       *string
	ToolUse    *ToolUse
	ToolResult *ToolResult
}

type Message struct {
	Role   Role
	Blocks []Block
}

type Request struct {
	// System holds parts 1a, 1c and 1d of harness §4.8.2, in order.
	System []TextBlock
	// Tools is part 1b: the catalog plus the session-memory tools.
	Tools           []ToolDef
	Messages        []Message
	MaxOutputTokens int
	// AllowCompaction lets the provider compact the context itself. Complete
	// refuses it unless the provider's compaction is Transparent.
	AllowCompaction bool
}

type Usage struct {
	InputTokens  int64
	OutputTokens int64
}

// Compaction is what a provider reports when it compacted the context itself.
// At least one field must be set (harness §4.6.6).
type Compaction struct {
	Summary           string
	ClearedToolUseIDs []string
}

// Response is the model's reply. Text and ToolCalls are LLM output: untrusted.
type Response struct {
	Text       string
	ToolCalls  []ToolUse
	Usage      Usage
	StopReason string
	Compaction *Compaction
}

type CompactionMode int

const (
	// CompactionNone: the provider never compacts.
	CompactionNone CompactionMode = iota
	// CompactionTransparent: it reports the summary text or the cleared
	// tool results, so the harness can record them.
	CompactionTransparent
	// CompactionOpaque: it compacts without saying what it kept. Disallowed.
	CompactionOpaque
)

type Caps struct {
	Compaction CompactionMode
}
