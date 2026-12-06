package anthropic

import (
	"encoding/json"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/morozj01/kaddie/pkg/llm"
)

// response maps the accumulated message. Thinking blocks are dropped: the
// harness records none, so none can be sent back. The model's text is joined
// in order; a tool call's arguments are its streamed text, valid or not.
//
// Usage.InputTokens counts every input token the call was billed for: the
// uncached ones plus those read from the prompt cache and those written to it.
// The API reports the three separately, and the harness's token estimate
// (harness §4.6.2) needs the size of the whole prompt.
func response(msg sdk.Message, args toolArguments) llm.Response {
	out := llm.Response{
		StopReason: string(msg.StopReason),
		Usage: llm.Usage{
			InputTokens:  msg.Usage.InputTokens + msg.Usage.CacheReadInputTokens + msg.Usage.CacheCreationInputTokens,
			OutputTokens: msg.Usage.OutputTokens,
		},
	}
	var text strings.Builder
	for i, b := range msg.Content {
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "tool_use":
			input := b.Input
			if buf := args[int64(i)]; buf != nil {
				input = json.RawMessage(buf.String())
			}
			out.ToolCalls = append(out.ToolCalls, llm.ToolUse{ID: b.ID, Name: b.Name, Arguments: input})
		}
	}
	out.Text = text.String()
	return out
}
