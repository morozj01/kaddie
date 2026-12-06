package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/morozj01/kaddie/pkg/llm"
	"github.com/morozj01/kaddie/pkg/tools/api"
)

// toolEntry is one tool the model may call: its definition and the compiled
// schema calls are parsed against.
type toolEntry struct {
	def     llm.ToolDef
	display string
	source  string
	memory  *MemoryTool
	schema  *jsonschema.Schema
	// schemaErr is why schema is nil: calls to the tool are refused.
	schemaErr error
}

// toolIndex is part 1b: the tools offered, in order, and how to find them.
type toolIndex struct {
	defs   []llm.ToolDef
	byName map[string]*toolEntry
}

// newToolIndex joins kaddie-tools' catalog with the session-memory tools, as
// harness §4.8.2 orders part 1b. A catalog entry that shares a memory tool's
// name is dropped, so the model never sees two tools of one name.
func newToolIndex(cat api.Catalog, memory []MemoryTool) (toolIndex, []string) {
	idx := toolIndex{byName: map[string]*toolEntry{}}
	var warnings []string
	add := func(e *toolEntry) {
		if _, dup := idx.byName[e.def.Name]; dup {
			warnings = append(warnings, fmt.Sprintf("tool %q is offered twice; the first stands", e.def.Name))
			return
		}
		e.schema, e.schemaErr = compileSchema(e.def.InputSchema)
		if e.schemaErr != nil {
			warnings = append(warnings, fmt.Sprintf("tool %q has a schema that does not compile: %v", e.def.Name, e.schemaErr))
		}
		idx.byName[e.def.Name] = e
		idx.defs = append(idx.defs, e.def)
	}
	reserved := map[string]bool{}
	for _, m := range memory {
		reserved[m.Def.Name] = true
	}
	for _, t := range cat.Tools {
		if reserved[t.WireName] {
			warnings = append(warnings, fmt.Sprintf("kaddie-tools offers %q, which the agent serves itself; the catalog's is ignored", t.WireName))
			continue
		}
		add(&toolEntry{
			def:     llm.ToolDef{Name: t.WireName, Description: t.Description, InputSchema: t.InputSchema},
			display: t.DisplayName, source: t.Source,
		})
	}
	for i := range memory {
		m := &memory[i]
		add(&toolEntry{def: m.Def, display: m.Def.Name, memory: m})
	}
	return idx, warnings
}

func compileSchema(raw json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	// A schema may not pull in anything from outside itself.
	c.UseLoader(jsonschema.SchemeURLLoader{})
	const url = "kaddie-tool-schema.json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	return c.Compile(url)
}

const maxParseMessage = 1 << 10

// parse strictly checks a call's arguments against the tool's schema
// (base §10.1): arguments that are not a JSON object, or that break the
// schema, are an error the model is told about.
func (e *toolEntry) parse(args json.RawMessage) error {
	if e.schemaErr != nil {
		return fmt.Errorf("the schema of tool %s is unusable, so it cannot be called", e.def.Name)
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err != nil {
		return fmt.Errorf("the arguments are not valid JSON: %v", err)
	}
	if _, ok := inst.(map[string]any); !ok {
		return fmt.Errorf("the arguments must be a JSON object")
	}
	if err := e.schema.Validate(inst); err != nil {
		return fmt.Errorf("the arguments do not match the schema of %s: %s", e.def.Name, cutUTF8(oneLine(err.Error()), maxParseMessage))
	}
	return nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
