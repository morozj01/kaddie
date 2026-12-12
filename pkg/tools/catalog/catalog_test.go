package catalog_test

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

func tool(name, description string) catalog.Builtin {
	return catalog.Builtin{
		Def: api.ToolDef{
			WireName: name, Description: description,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`),
		},
		Handle: func(context.Context, catalog.Call) (catalog.Result, error) { return catalog.Result{}, nil },
	}
}

func mustNew(t *testing.T, tools ...catalog.Builtin) *catalog.Catalog {
	t.Helper()
	c, err := catalog.New(tools, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func names(c *catalog.Catalog) []string {
	var out []string
	for _, d := range c.API().Tools {
		out = append(out, d.WireName)
	}
	return out
}

func TestTT1_ListsBuiltinsInCodeOrderAndTheSameConfigHashesAlike(t *testing.T) {
	order := []string{"list_api_resources", "describe_type", "list_resources", "get_resource"}
	var tools []catalog.Builtin
	for _, n := range order {
		tools = append(tools, tool(n, "d "+n))
	}
	a, b := mustNew(t, tools...), mustNew(t, tools...)
	if got := strings.Join(names(a), ","); got != strings.Join(order, ",") {
		t.Errorf("order = %s, want %v", got, order)
	}
	if a.Hash() != b.Hash() {
		t.Errorf("two replicas with one config report %s and %s", a.Hash(), b.Hash())
	}
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(a.Hash()) {
		t.Errorf("hash = %q", a.Hash())
	}
	if a.API().CatalogHash != a.Hash() {
		t.Error("the served hash is not the catalog's")
	}
	swapped := mustNew(t, tools[1], tools[0], tools[2], tools[3])
	if swapped.Hash() == a.Hash() {
		t.Error("the order of the tools does not change the hash")
	}
	for _, d := range a.API().Tools {
		if d.Kind != api.KindBuiltin || d.Source != "" || d.DisplayName != d.WireName {
			t.Errorf("%s: kind %q source %q display %q", d.WireName, d.Kind, d.Source, d.DisplayName)
		}
	}
}

func TestTT1_UnavailableNamesEachUnservedSourceWithItsReason(t *testing.T) {
	un := []api.Unavailable{{Source: "grafana", Reason: "SecretNotMounted"}, {Source: "prom", Tool: "query_metrics", Reason: "SchemaInvalid"}}
	c, err := catalog.New([]catalog.Builtin{tool("get_resource", "d")}, un)
	if err != nil {
		t.Fatal(err)
	}
	got := c.API().Unavailable
	if len(got) != 2 || got[0] != un[0] || got[1] != un[1] {
		t.Errorf("unavailable = %+v", got)
	}
	if c.Hash() != mustNew(t, tool("get_resource", "d")).Hash() {
		t.Error("an unavailable entry changed the hash, which covers the tool list only")
	}
}

func TestNew_Refusals(t *testing.T) {
	for name, tools := range map[string][]catalog.Builtin{
		"duplicate wire name": {tool("a", "x"), tool("a", "y")},
		"bad wire name":       {tool("has space", "x")},
		"too long":            {tool(strings.Repeat("a", 65), "x")},
		"double underscore":   {tool("grafana__q", "x")},
		"empty name":          {tool("", "x")},
		"no handler":          {{Def: tool("a", "x").Def}},
		"schema not compiled": {{Def: api.ToolDef{WireName: "a", InputSchema: json.RawMessage(`{"type":"string"}`)}, Handle: tool("a", "").Handle}},
	} {
		if _, err := catalog.New(tools, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTT2_OldHashServedWhenTheDefinitionIsIdenticalAndRefusedWhenItDiffersOrIsGone(t *testing.T) {
	v1 := mustNew(t, tool("same", "d"), tool("changes", "old text"), tool("goes", "d"))
	v2 := mustNew(t, tool("same", "d"), tool("changes", "new text"), tool("added", "d"))
	store := catalog.NewStore(v1)
	store.Replace(v2)

	if e, err := store.Resolve("same", v1.Hash()); err != nil || e.Def.WireName != "same" {
		t.Errorf("identical tool under the old hash: %v", err)
	}
	if _, err := store.Resolve("changes", v1.Hash()); !errors.Is(err, catalog.ErrCatalogChanged) {
		t.Errorf("changed tool under the old hash: %v", err)
	}
	if _, err := store.Resolve("goes", v1.Hash()); !errors.Is(err, catalog.ErrCatalogChanged) {
		t.Errorf("removed tool under the old hash: %v", err)
	}
	if _, err := store.Resolve("added", v1.Hash()); !errors.Is(err, catalog.ErrCatalogChanged) {
		t.Errorf("a tool the old catalog never had: %v", err)
	}
	if _, err := store.Resolve("same", "sha256:unknown"); !errors.Is(err, catalog.ErrCatalogChanged) {
		t.Errorf("a hash this replica never served: %v", err)
	}
	if _, err := store.Resolve("changes", v2.Hash()); err != nil {
		t.Errorf("the current hash: %v", err)
	}
	if _, err := store.Resolve("goes", v2.Hash()); !errors.Is(err, catalog.ErrUnknownTool) {
		t.Errorf("a tool the current catalog lacks, under the current hash: %v", err)
	}
	if store.Current().Hash() != v2.Hash() {
		t.Error("Replace did not make the new catalog current")
	}
}

func TestStore_ReplaceWithTheSameHashKeepsHistory(t *testing.T) {
	v1 := mustNew(t, tool("a", "d"))
	store := catalog.NewStore(v1)
	store.Replace(mustNew(t, tool("a", "d")))
	if _, err := store.Resolve("a", v1.Hash()); err != nil {
		t.Error(err)
	}
}

func TestJSONLeavesRedactionTagsReadable(t *testing.T) {
	got, err := catalog.JSON(map[string]any{"v": "<redacted:env:0a1b2c3d>"})
	if err != nil || got != `{"v":"<redacted:env:0a1b2c3d>"}` {
		t.Errorf("JSON = %q, %v", got, err)
	}
}
