package discovery

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/morozj01/kaddie/pkg/tools/api"
	"github.com/morozj01/kaddie/pkg/tools/attribution"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
)

// Deps are what the discovery tools need.
type Deps struct {
	Service *Service
	Schemas SchemaSource
	// Text redacts describe_type's result, which carries text a CRD's author
	// wrote.
	Text TextRedactor
}

// TextRedactor is pkg/redact's RedactText.
type TextRedactor interface {
	RedactText(ctx context.Context, text string) (string, error)
}

const (
	contentJSON = "application/json"

	listAPIResourcesDescription = "List every API resource type in the cluster with its status: " +
		"`readable` (its instances can be listed and read), `type-only` (the type is known, its instances can't be read) " +
		"or `read-proposed` (type-only, and a read proposal for it is open). " +
		"Each entry has group, version, resource (plural), kind and whether it is namespaced. " +
		"Call it first to find the kind names the other tools take."

	describeTypeDescription = "Describe an API resource type: its scope, served versions, short names, status, " +
		"printer columns (custom resources) and a summary of its schema. Works for type-only types too. " +
		"It returns the type, never an instance. `kind` is a Kind or a plural resource name, in any case; " +
		"pass `group` when the name exists in several groups."
)

// Tools returns the discovery tools in catalog order.
func Tools(d Deps) []catalog.Builtin {
	return []catalog.Builtin{
		{
			Def: api.ToolDef{
				WireName:    "list_api_resources",
				Description: listAPIResourcesDescription,
				InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
			},
			Handle: d.listAPIResources,
		},
		{
			Def: api.ToolDef{
				WireName:    "describe_type",
				Description: describeTypeDescription,
				InputSchema: json.RawMessage(`{"type":"object","properties":{` +
					`"kind":{"type":"string","minLength":1,"maxLength":253,"description":"Kind or plural resource name, any case."},` +
					`"group":{"type":"string","maxLength":253,"description":"API group; empty for the core group. Omit to search every group."}},` +
					`"required":["kind"]}`),
			},
			Handle: d.describeType,
		},
	}
}

func (d Deps) listAPIResources(context.Context, catalog.Call) (catalog.Result, error) {
	snap := d.Service.Snapshot()
	if snap == nil {
		return catalog.Result{}, api.NewError(api.ReasonInternal, "API discovery has not finished yet")
	}
	b, err := json.Marshal(snap.Types)
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{ContentType: contentJSON, Content: string(b), Attribution: attribution.None()}, nil
}

// Description is describe_type's result.
type Description struct {
	Group          string         `json:"group"`
	Version        string         `json:"version"`
	Kind           string         `json:"kind"`
	Resource       string         `json:"resource"`
	Scope          string         `json:"scope"`
	ShortNames     []string       `json:"shortNames,omitempty"`
	Versions       []string       `json:"versions"`
	Status         Status         `json:"status"`
	PrinterColumns []Column       `json:"printerColumns,omitempty"`
	Schema         map[string]any `json:"schema,omitempty"`
	SchemaNote     string         `json:"schemaNote,omitempty"`
}

func (d Deps) describeType(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var args struct {
		Kind  string  `json:"kind"`
		Group *string `json:"group"`
	}
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	t, err := d.Service.Lookup(args.Kind, args.Group)
	if err != nil {
		return catalog.Result{}, err
	}
	desc := Description{
		Group: t.Group, Version: t.Version, Kind: t.Kind, Resource: t.Resource,
		Scope: "Cluster", ShortNames: t.ShortNames, Versions: t.Versions, Status: t.Status,
	}
	if t.Namespaced {
		desc.Scope = "Namespaced"
	}
	summary, cols, err := d.Schemas.Schema(ctx, t)
	if err != nil {
		desc.SchemaNote = "the schema is unavailable: " + err.Error()
	}
	desc.Schema, desc.PrinterColumns = summary, cols
	b, err := json.Marshal(desc)
	if err != nil {
		return catalog.Result{}, fmt.Errorf("describe_type: %w", err)
	}
	content, err := d.Text.RedactText(ctx, string(b))
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{ContentType: contentJSON, Content: content, Attribution: attribution.None()}, nil
}
