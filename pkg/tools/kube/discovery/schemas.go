package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/client-go/openapi"
)

// Column is a printer column of a custom resource.
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	JSONPath string `json:"jsonPath"`
}

// SchemaSource describes a type's schema. The summary is the type's own
// fields, never an instance.
type SchemaSource interface {
	Schema(ctx context.Context, t Type) (summary map[string]any, columns []Column, err error)
}

// KubeSchemas reads a custom resource's schema from its CRD and any other
// type's from the API server's OpenAPI v3 documents.
type KubeSchemas struct {
	CRDs    *CRDs
	OpenAPI func() openapi.Client
}

const (
	summaryDepth    = 4
	summaryDescrMax = 200
)

func (k KubeSchemas) Schema(ctx context.Context, t Type) (map[string]any, []Column, error) {
	if t.Group != "" {
		crd, err := k.CRDs.Get(ctx, t.Resource+"."+t.Group)
		if err != nil {
			return nil, nil, err
		}
		if crd != nil {
			return crdSchema(crd.Spec.Versions, t.Version)
		}
	}
	doc, err := k.openAPIDoc(t)
	if err != nil {
		return nil, nil, err
	}
	return summarizeOpenAPI(doc, t)
}

func (k KubeSchemas) openAPIDoc(t Type) (map[string]any, error) {
	paths, err := k.OpenAPI().Paths()
	if err != nil {
		return nil, fmt.Errorf("OpenAPI paths: %w", err)
	}
	key := "apis/" + t.Group + "/" + t.Version
	if t.Group == "" {
		key = "api/" + t.Version
	}
	gv, ok := paths[key]
	if !ok {
		return nil, fmt.Errorf("the API server publishes no OpenAPI document for %s", key)
	}
	raw, err := gv.Schema("application/json")
	if err != nil {
		return nil, fmt.Errorf("OpenAPI document %s: %w", key, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("OpenAPI document %s: %w", key, err)
	}
	return doc, nil
}

func summarizeOpenAPI(doc map[string]any, t Type) (map[string]any, []Column, error) {
	schemas, _ := nested(doc, "components", "schemas").(map[string]any)
	for _, s := range schemas {
		m, _ := s.(map[string]any)
		gvks, _ := m["x-kubernetes-group-version-kind"].([]any)
		for _, g := range gvks {
			e, _ := g.(map[string]any)
			if e["group"] == t.Group && e["version"] == t.Version && e["kind"] == t.Kind {
				return summarize(m, schemas, summaryDepth, true), nil, nil
			}
		}
	}
	return nil, nil, fmt.Errorf("the OpenAPI document has no schema for kind %s", t.Kind)
}

func crdSchema(versions []apiextensionsv1.CustomResourceDefinitionVersion, want string) (map[string]any, []Column, error) {
	for _, v := range versions {
		if v.Name != want {
			continue
		}
		var cols []Column
		for _, c := range v.AdditionalPrinterColumns {
			cols = append(cols, Column{Name: c.Name, Type: c.Type, JSONPath: c.JSONPath})
		}
		if v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
			return nil, cols, nil
		}
		raw, err := json.Marshal(v.Schema.OpenAPIV3Schema)
		if err != nil {
			return nil, nil, err
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, nil, err
		}
		return summarize(m, nil, summaryDepth, true), cols, nil
	}
	return nil, nil, fmt.Errorf("the CRD serves no version %s", want)
}

func nested(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

// summarize reduces a schema to what a model needs to read an object of the
// type: names, types, one-line descriptions, required and enum, to depth
// levels. $ref resolves into schemas.
func summarize(s map[string]any, schemas map[string]any, depth int, top bool) map[string]any {
	s = resolve(s, schemas)
	out := map[string]any{}
	if t, ok := s["type"].(string); ok {
		out["type"] = t
	}
	if f, ok := s["format"].(string); ok {
		out["format"] = f
	}
	if d, ok := s["description"].(string); ok && d != "" {
		out["description"] = shortDescription(d)
	}
	if e, ok := s["enum"].([]any); ok {
		out["enum"] = e
	}
	if r, ok := s["required"].([]any); ok && len(r) > 0 {
		out["required"] = r
	}
	if p, _ := s["x-kubernetes-preserve-unknown-fields"].(bool); p {
		out["preserveUnknownFields"] = true
	}
	if depth <= 0 {
		return out
	}
	if props, ok := s["properties"].(map[string]any); ok {
		names := make([]string, 0, len(props))
		for n := range props {
			names = append(names, n)
		}
		sort.Strings(names)
		sub := map[string]any{}
		for _, n := range names {
			child, _ := props[n].(map[string]any)
			if top && n == "metadata" {
				sub[n] = map[string]any{"type": "object", "description": "Standard object metadata."}
				continue
			}
			sub[n] = summarize(child, schemas, depth-1, false)
		}
		out["properties"] = sub
	}
	if items, ok := s["items"].(map[string]any); ok {
		out["items"] = summarize(items, schemas, depth-1, false)
	}
	if ap, ok := s["additionalProperties"].(map[string]any); ok {
		out["additionalProperties"] = summarize(ap, schemas, depth-1, false)
	}
	return out
}

// resolve follows a $ref, or an allOf of one ref (how OpenAPI v3 attaches a
// description to a referenced type), and merges what the node adds.
func resolve(s map[string]any, schemas map[string]any) map[string]any {
	for range 8 {
		ref, _ := s["$ref"].(string)
		if ref == "" {
			if all, ok := s["allOf"].([]any); ok && len(all) == 1 {
				if one, ok := all[0].(map[string]any); ok {
					merged := map[string]any{}
					for k, v := range one {
						merged[k] = v
					}
					for k, v := range s {
						if k != "allOf" {
							merged[k] = v
						}
					}
					s = merged
					continue
				}
			}
			return s
		}
		target, ok := schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		if !ok {
			return map[string]any{}
		}
		merged := map[string]any{}
		for k, v := range target {
			merged[k] = v
		}
		for k, v := range s {
			if k != "$ref" {
				merged[k] = v
			}
		}
		s = merged
	}
	return s
}

func shortDescription(d string) string {
	d = strings.Join(strings.Fields(d), " ")
	if i := strings.Index(d, ". "); i >= 0 {
		d = d[:i+1]
	}
	if len(d) > summaryDescrMax {
		d = strings.ToValidUTF8(d[:summaryDescrMax], "") + "..."
	}
	return d
}
