package anthropic

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"github.com/morozj01/kaddie/pkg/llm"
)

// params maps a request onto a Messages call. It sets no temperature, top_p or
// top_k, no thinking, and nothing that turns on context management or
// compaction: the non-beta MessageNewParams can't carry them. The harness
// owns compaction (harness §4.6).
//
// Prompt caching: the Messages API renders tools, then system, then messages.
// One breakpoint on the last tool and one on the last system block marked
// CacheBreak make the tools and the static system parts one cached prefix
// (harness §4.8.2).
func (p *Provider) params(req llm.Request) (sdk.MessageNewParams, error) {
	if req.AllowCompaction {
		return sdk.MessageNewParams{}, errors.New("provider compaction is not supported")
	}
	maxTokens := req.MaxOutputTokens
	if maxTokens <= 0 {
		maxTokens = p.cfg.MaxOutputTokens
	}
	out := sdk.MessageNewParams{Model: sdk.Model(p.cfg.Model), MaxTokens: int64(maxTokens)}

	cacheBreak := -1
	for i, b := range req.System {
		out.System = append(out.System, sdk.TextBlockParam{Text: b.Text})
		if b.CacheBreak {
			cacheBreak = i
		}
	}
	if cacheBreak >= 0 {
		out.System[cacheBreak].CacheControl = sdk.NewCacheControlEphemeralParam()
	}

	for _, t := range req.Tools {
		schema, err := inputSchema(t.InputSchema)
		if err != nil {
			return sdk.MessageNewParams{}, fmt.Errorf("tool %q: %w", t.Name, err)
		}
		tool := sdk.ToolParam{Name: t.Name, InputSchema: schema}
		if t.Description != "" {
			tool.Description = sdk.String(t.Description)
		}
		out.Tools = append(out.Tools, sdk.ToolUnionParam{OfTool: &tool})
	}
	if n := len(out.Tools); n > 0 {
		out.Tools[n-1].OfTool.CacheControl = sdk.NewCacheControlEphemeralParam()
	}

	for i, m := range req.Messages {
		blocks := make([]sdk.ContentBlockParamUnion, 0, len(m.Blocks))
		for j, b := range m.Blocks {
			cb, err := contentBlock(b)
			if err != nil {
				return sdk.MessageNewParams{}, fmt.Errorf("message %d block %d: %w", i, j, err)
			}
			blocks = append(blocks, cb)
		}
		switch m.Role {
		case llm.RoleUser:
			out.Messages = append(out.Messages, sdk.NewUserMessage(blocks...))
		case llm.RoleAssistant:
			out.Messages = append(out.Messages, sdk.NewAssistantMessage(blocks...))
		default:
			return sdk.MessageNewParams{}, fmt.Errorf("message %d: unknown role %q", i, m.Role)
		}
	}
	return out, nil
}

func contentBlock(b llm.Block) (sdk.ContentBlockParamUnion, error) {
	set := 0
	for _, ok := range []bool{b.Text != nil, b.ToolUse != nil, b.ToolResult != nil} {
		if ok {
			set++
		}
	}
	if set != 1 {
		return sdk.ContentBlockParamUnion{}, fmt.Errorf("block must set exactly one of Text, ToolUse and ToolResult, has %d", set)
	}
	switch {
	case b.Text != nil:
		return sdk.NewTextBlock(*b.Text), nil
	case b.ToolUse != nil:
		return sdk.NewToolUseBlock(b.ToolUse.ID, replayArguments(b.ToolUse.Arguments), b.ToolUse.Name), nil
	default:
		r := sdk.ToolResultBlockParam{ToolUseID: b.ToolResult.ToolUseID}
		if b.ToolResult.IsError {
			r.IsError = sdk.Bool(true)
		}
		if b.ToolResult.Content != "" {
			r.Content = []sdk.ToolResultBlockParamContentUnion{{OfText: &sdk.TextBlockParam{Text: b.ToolResult.Content}}}
		}
		return sdk.ContentBlockParamUnion{OfToolResult: &r}, nil
	}
}

// replayArguments is what a model's earlier tool call looks like when sent
// back. The API needs a JSON object there, and a call the model made with
// malformed arguments has none; the tool_result that answered it carries the
// error, so the call is replayed with empty arguments.
func replayArguments(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	var obj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &obj) != nil || obj == nil {
		return json.RawMessage(`{}`)
	}
	return trimmed
}

// inputSchema is the tool's JSON Schema, sent as written. The SDK's own
// schema fields would reorder the keys they don't model (additionalProperties,
// $defs, ...) differently on every call and break the cached prefix, so the
// bytes go in whole. The API needs "type":"object" and the SDK omits an empty
// schema, so a schema without a type gets one and a missing schema becomes an
// object with no properties.
func inputSchema(raw json.RawMessage) (sdk.ToolInputSchemaParam, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		raw = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return sdk.ToolInputSchemaParam{}, errors.New("input schema is not a JSON object")
	}
	if t, ok := fields["type"]; !ok {
		fields["type"] = json.RawMessage(`"object"`)
		raw, _ = json.Marshal(fields) // sorted keys: stable
	} else if string(t) != `"object"` {
		return sdk.ToolInputSchemaParam{}, fmt.Errorf("input schema type must be \"object\", is %s", t)
	}
	var s sdk.ToolInputSchemaParam
	param.SetJSON(raw, &s)
	return s, nil
}
