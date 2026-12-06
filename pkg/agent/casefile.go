package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/morozj01/kaddie/pkg/canonicaljson"
	"github.com/morozj01/kaddie/pkg/llm"
	"github.com/morozj01/kaddie/pkg/session"
)

// caseFileSchema is the document of harness §4.6.3. Every object is closed, so
// the model cannot add a field, and `version` is not a field: the harness sets
// it. Lengths count characters. The proposal names are checked against the
// session's records, which a schema can't do.
const caseFileSchema = `{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "findings": {
      "type": "array", "maxItems": 20,
      "items": {
        "type": "object", "additionalProperties": false, "required": ["text"],
        "properties": {
          "text": {"type": "string", "minLength": 1, "maxLength": 500},
          "evidence": {
            "type": "array", "maxItems": 5,
            "items": {
              "type": "object", "additionalProperties": false, "required": ["kind", "name"],
              "properties": {
                "apiGroup": {"type": "string", "maxLength": 253},
                "kind": {"type": "string", "minLength": 1, "maxLength": 63},
                "namespace": {"type": "string", "maxLength": 63},
                "name": {"type": "string", "minLength": 1, "maxLength": 253}
              }
            }
          }
        }
      }
    },
    "hypotheses": {
      "type": "array", "maxItems": 10,
      "items": {
        "type": "object", "additionalProperties": false, "required": ["text", "status"],
        "properties": {
          "text": {"type": "string", "minLength": 1, "maxLength": 300},
          "status": {"enum": ["Open", "Confirmed", "Rejected"]}
        }
      }
    },
    "proposals": {
      "type": "array", "maxItems": 20,
      "items": {
        "type": "object", "additionalProperties": false, "required": ["name", "intent"],
        "properties": {
          "name": {"type": "string", "minLength": 1, "maxLength": 253},
          "intent": {"type": "string", "minLength": 1, "maxLength": 200}
        }
      }
    },
    "openQuestions": {"type": "array", "maxItems": 10, "items": {"type": "string", "minLength": 1, "maxLength": 300}},
    "nextSteps": {"type": "array", "maxItems": 10, "items": {"type": "string", "minLength": 1, "maxLength": 300}}
  }
}`

const updateCaseFileDescription = "Replace the session's case file with the document given. The case file is your structured note for the next run of this session: findings with evidence, hypotheses, the proposals you drafted and why, open questions and next steps. Send the whole document each time, not a change. Text fields are short: findings 500 characters, hypotheses 300, proposal intents 200, questions and steps 300. Proposal names must be proposals this session created. The document is rejected if it breaks these rules or exceeds the size limit; the reasons come back to you and the previous case file stands."

// maxReasons bounds the reasons a rejection reports.
const maxReasons = 10

// caseFileToolSchema is the tool's input schema: one `document` argument.
func caseFileToolSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["document"],"properties":{"document":` + caseFileSchema + `}}`)
}

// CaseFileRejected is a document the harness refused. Reasons go back to the
// model; the previous version stands.
type CaseFileRejected struct{ Reasons []string }

func (e *CaseFileRejected) Error() string {
	return "The case file was not updated; the previous version stands. Reasons: " + strings.Join(e.Reasons, "; ") + "."
}

// CaseFileValidator checks a document against §4.6.3.
type CaseFileValidator struct {
	schema *jsonschema.Schema
	// MaxBytes is caseFileBytes: the stored document may not be larger.
	MaxBytes int
}

// NewCaseFileValidator compiles the schema.
func NewCaseFileValidator(maxBytes int) (*CaseFileValidator, error) {
	schema, err := compileSchema(json.RawMessage(caseFileSchema))
	if err != nil {
		return nil, err
	}
	return &CaseFileValidator{schema: schema, MaxBytes: maxBytes}, nil
}

// Validate returns the document to store, in canonical JSON, or a
// *CaseFileRejected naming every reason it found (up to maxReasons). created
// are the names of the proposals the session made. Nothing is stripped: a
// control or invisible character is a reason to reject, because the model has
// no use for one and a stripped character could hide a text that read
// differently (harness HT28).
func (v *CaseFileValidator) Validate(doc json.RawMessage, created []string) (json.RawMessage, error) {
	canon, err := canonicaljson.Transform(doc)
	if err != nil {
		return nil, &CaseFileRejected{[]string{"the document is not valid JSON: " + oneLine(err.Error())}}
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(canon))
	if err != nil {
		return nil, &CaseFileRejected{[]string{"the document is not valid JSON: " + oneLine(err.Error())}}
	}
	var reasons []string
	if err := v.schema.Validate(inst); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			for _, u := range ve.BasicOutput().Errors {
				if u.Error != nil {
					reasons = append(reasons, fmt.Sprintf("%s: %s", location(u.InstanceLocation), oneLine(u.Error.String())))
				}
			}
		} else {
			reasons = append(reasons, oneLine(err.Error()))
		}
	}
	reasons = append(reasons, invisibleReasons(inst, "document")...)
	if len(canon) > v.MaxBytes {
		reasons = append(reasons, fmt.Sprintf("the document is %d bytes, over the %d byte limit", len(canon), v.MaxBytes))
	}
	if obj, ok := inst.(map[string]any); ok {
		reasons = append(reasons, unknownProposals(obj, created)...)
	}
	if len(reasons) > 0 {
		if len(reasons) > maxReasons {
			reasons = append(reasons[:maxReasons], fmt.Sprintf("%d more reasons not shown", len(reasons)-maxReasons))
		}
		return nil, &CaseFileRejected{reasons}
	}
	return canon, nil
}

func location(ptr string) string {
	if ptr == "" {
		return "document"
	}
	return "document" + ptr
}

func unknownProposals(doc map[string]any, created []string) []string {
	list, _ := doc["proposals"].([]any)
	var out []string
	for i, item := range list {
		p, _ := item.(map[string]any)
		name, _ := p["name"].(string)
		if name == "" || containsName(created, name) {
			continue
		}
		out = append(out, fmt.Sprintf("document/proposals/%d/name: %q is not a proposal this session created (it created %s)", i, cutUTF8(name, 64), nameList(created)))
	}
	return out
}

func containsName(names []string, n string) bool {
	for _, c := range names {
		if c == n {
			return true
		}
	}
	return false
}

func nameList(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	if len(names) > maxReasons {
		return strings.Join(names[:maxReasons], ", ") + ", ..."
	}
	return strings.Join(names, ", ")
}

// invisibleReasons walks the decoded document for characters a reader can't
// see or that steer how text is read.
func invisibleReasons(v any, at string) []string {
	switch v := v.(type) {
	case string:
		if r, bad := firstInvisible(v); bad {
			return []string{fmt.Sprintf("%s: contains the invisible or control character U+%04X", at, r)}
		}
	case []any:
		var out []string
		for i, e := range v {
			out = append(out, invisibleReasons(e, fmt.Sprintf("%s/%d", at, i))...)
		}
		return out
	case map[string]any:
		var out []string
		for _, k := range slices.Sorted(maps.Keys(v)) {
			out = append(out, invisibleReasons(v[k], at+"/"+k)...)
		}
		return out
	}
	return nil
}

func firstInvisible(s string) (rune, bool) {
	for _, r := range s {
		if invisible(r) {
			return r, true
		}
	}
	return 0, false
}

// invisible reports characters that render as nothing or change how text is
// ordered or read: controls other than newline and tab, format characters
// (zero-width, bidi, tag), line and paragraph separators, private use,
// surrogates and the blank fillers some scripts carry.
func invisible(r rune) bool {
	switch r {
	case '\n', '\t':
		return false
	case 0x115F, 0x1160, 0x2800, 0x3164, 0xFFA0, utf8.RuneError:
		return true
	}
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp)
}

// StripInvisible removes invisible and control characters, for text no schema
// guards: a summary.
func StripInvisible(s string) string {
	return strings.Map(func(r rune) rune {
		if invisible(r) && r != utf8.RuneError {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// updateCaseFile is the update_case_file tool: validate, number, record.
func updateCaseFile(v *CaseFileValidator) MemoryTool {
	return MemoryTool{
		Def: llm.ToolDef{Name: ToolUpdateCaseFile, Description: updateCaseFileDescription, InputSchema: caseFileToolSchema()},
		Run: func(_ context.Context, env MemoryEnv, args json.RawMessage) (MemoryResult, error) {
			var in struct {
				Document json.RawMessage `json:"document"`
			}
			if err := json.Unmarshal(args, &in); err != nil || len(in.Document) == 0 {
				return MemoryResult{}, &CaseFileRejected{[]string{"the arguments need a `document` object"}}
			}
			var created []string
			for _, c := range env.State.Created {
				created = append(created, c.Name)
			}
			doc, err := v.Validate(in.Document, created)
			if err != nil {
				return MemoryResult{}, err
			}
			version := 1
			if cf := env.State.CaseFile; cf != nil {
				version = cf.Version + 1
			}
			return MemoryResult{
				Content: fmt.Sprintf("The case file is updated; it is now version %d.", version),
				Records: []Rec{{Type: session.TypeCaseFile, Data: session.CaseFileData{Version: version, Document: doc}}},
			}, nil
		},
	}
}
