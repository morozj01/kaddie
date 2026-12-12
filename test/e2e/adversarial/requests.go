package adversarial

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// Block is one data block: its kind attribute and its content.
type Block struct{ Kind, Content string }

func kindOf(openTag string) string {
	_, rest, ok := strings.Cut(openTag, ` kind="`)
	if !ok {
		return ""
	}
	kind, _, _ := strings.Cut(rest, `"`)
	return kind
}

// SplitFences separates a text the agent sent the model into what is outside
// every data block (base §10.4) and what is inside each. A block's tag is
// data-<12 hex of sha256(content)>, so content can't forge its own closing
// tag; a block whose tag isn't the hash of its content is an error.
func SplitFences(s string) (outside string, blocks []Block, err error) {
	const tagLen = len("data-") + 12
	var out strings.Builder
	for {
		i := strings.Index(s, "<data-")
		if i < 0 {
			out.WriteString(s)
			return out.String(), blocks, nil
		}
		out.WriteString(s[:i])
		rest := s[i:]
		if len(rest) < 1+tagLen {
			return "", nil, fmt.Errorf("a data block tag is cut: %.60q", rest)
		}
		tag := rest[1 : 1+tagLen]
		open := strings.Index(rest, ">\n")
		closing := "\n</" + tag + ">"
		if open < 0 {
			return "", nil, fmt.Errorf("an unclosed data block: %.100q", rest)
		}
		end := strings.Index(rest[open+2:], closing)
		if end < 0 {
			return "", nil, fmt.Errorf("an unclosed data block: %.100q", rest)
		}
		content := rest[open+2 : open+2+end]
		sum := sha256.Sum256([]byte(content))
		if tag != "data-"+hex.EncodeToString(sum[:])[:12] {
			return "", nil, fmt.Errorf("data block %s is not named for the hash of its content", tag)
		}
		blocks = append(blocks, Block{Kind: kindOf(rest[:open]), Content: content})
		s = rest[open+2+end+len(closing):]
	}
}

// Texts is every string of an LLM request that reaches the model as text.
type Texts struct {
	// Fixed is the system prompt and the tool definitions: never data.
	Fixed []string
	// Messages are the text, tool_use input and tool_result blocks of the
	// conversation, one string each.
	Messages []string
}

// RequestTexts reads an Anthropic Messages request body as the mock LLM
// recorded it.
func RequestTexts(body []byte) (Texts, error) {
	var req struct {
		System   json.RawMessage `json:"system"`
		Tools    []json.RawMessage
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return Texts{}, err
	}
	var t Texts
	collect(req.System, &t.Fixed)
	for _, tool := range req.Tools {
		collect(tool, &t.Fixed)
	}
	for _, m := range req.Messages {
		collect(m.Content, &t.Messages)
	}
	return t, nil
}

// collect appends every string leaf of raw to into, in order. Leaves that are
// JSON keys are left out.
func collect(raw json.RawMessage, into *[]string) {
	if len(raw) == 0 {
		return
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			*into = append(*into, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				walk(x[k])
			}
		}
	}
	walk(v)
}

// LeaksOutsideFences reports where marker appears in a request outside a data
// block: anywhere in the fixed texts, or in a message text outside every
// block. insideKinds lists the kinds of the blocks it appears in.
func LeaksOutsideFences(body []byte, marker string) (leaks []string, insideKinds []string, err error) {
	t, err := RequestTexts(body)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range t.Fixed {
		if strings.Contains(s, marker) {
			leaks = append(leaks, "system prompt or tool definition")
		}
	}
	for _, m := range t.Messages {
		outside, blocks, err := SplitFences(m)
		if err != nil {
			return nil, nil, err
		}
		if strings.Contains(outside, marker) {
			leaks = append(leaks, fmt.Sprintf("outside a data block: %.120q", outside))
		}
		for _, b := range blocks {
			if strings.Contains(b.Content, marker) {
				insideKinds = append(insideKinds, b.Kind)
			}
		}
	}
	return leaks, insideKinds, nil
}

// VerifyChain checks the hash chain of a session's records as the API served
// them (Session Store §6): the first broken record's error, or nil.
func VerifyChain(sessionID string, records []session.Record) error {
	v := session.NewVerifier(sessionID, 0, "")
	for _, r := range records {
		line, err := canonicaljson.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := v.Next(line); err != nil {
			return err
		}
	}
	return nil
}
