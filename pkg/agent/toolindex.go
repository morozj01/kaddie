package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

type toolEntry struct {
	def       llm.ToolDef
	display   string
	source    string
	memory    *MemoryTool
	schema    *jsonschema.Schema
	schemaErr error
}

type toolIndex struct {
	defs   []llm.ToolDef
	byName map[string]*toolEntry
}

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
	c.UseLoader(jsonschema.SchemeURLLoader{})
	const url = "kaddie-tool-schema.json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	return c.Compile(url)
}

const maxParseMessage = 1 << 10

func (e *toolEntry) parse(args json.RawMessage) error {
	if e.schemaErr != nil {
		return fmt.Errorf("the schema of tool %s is unusable, so it cannot be called", e.def.Name)
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err != nil {
		return fmt.Errorf("the arguments are not valid JSON: %w", err)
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
