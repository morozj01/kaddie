package redact

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// target is a scalar field a CRD schema marks as always redacted (class
// ClassSchema): format password or byte, or a property name with a strong
// term. Steps run from the object root.
type target []targetStep

// targetStep is one step of a target: a property name, any map key
// (additionalProperties), or any list element (items).
type targetStep struct {
	name    string
	anyKey  bool
	anyElem bool
}

// maxSchemaDepth bounds the walk of an openAPIV3Schema. A structural schema
// is a finite tree; one deeper than this isn't one the walk can vouch for.
const maxSchemaDepth = 64

// schemaTargets returns the targets for gvk, from the cache while the CRD's
// resourceVersion is unchanged. A kind no CRD serves has none. A CRD that
// can't be read, has no schema for gvk.Version, or whose schema can't be
// walked fails the read (stageCRDRead, stageCRDSchema).
func (r *Redactor) schemaTargets(ctx context.Context, gvk schema.GroupVersionKind) ([]target, error) {
	crd, err := r.crds.CRD(ctx, gvk.GroupKind())
	if err != nil {
		return nil, fail(stageCRDRead)
	}
	if crd == nil {
		return nil, nil
	}
	rv := crd.ResourceVersion
	if rv != "" {
		r.targets.mu.Lock()
		e, ok := r.targets.entries[gvk]
		r.targets.mu.Unlock()
		if ok && e.resourceVersion == rv {
			return e.targets, nil
		}
	}
	root, ok := schemaFor(crd, gvk.Version)
	if !ok {
		return nil, fail(stageCRDSchema)
	}
	targets, err := targetsOf(root)
	if err != nil {
		return nil, err
	}
	if rv != "" {
		r.targets.mu.Lock()
		r.targets.entries[gvk] = targetEntry{resourceVersion: rv, targets: targets}
		r.targets.mu.Unlock()
	}
	return targets, nil
}

func schemaFor(crd *apiextensionsv1.CustomResourceDefinition, version string) (*apiextensionsv1.JSONSchemaProps, bool) {
	for _, v := range crd.Spec.Versions {
		if v.Name == version {
			if v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
				return nil, false
			}
			return v.Schema.OpenAPIV3Schema, true
		}
	}
	return nil, false
}

// targetsOf walks an openAPIV3Schema. Descriptions aren't inspected, a
// reference-field property is never a target, and a subtree under
// x-kubernetes-preserve-unknown-fields with no properties yields none (the
// walker covers it). A schema that isn't structural (tuple-form items) or
// nests deeper than maxSchemaDepth fails with stageCRDSchema.
func targetsOf(props *apiextensionsv1.JSONSchemaProps) ([]target, error) {
	var out []target
	if err := collectTargets(props, nil, false, 0, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func collectTargets(p *apiextensionsv1.JSONSchemaProps, at target, strongName bool, depth int, out *[]target) error {
	if depth > maxSchemaDepth {
		return fail(stageCRDSchema)
	}
	if isScalarSchema(p) {
		if strongName || p.Format == "password" || p.Format == "byte" {
			*out = append(*out, slices.Clone(at))
		}
		return nil
	}
	for name, sub := range p.Properties {
		if classify(name) == reference {
			continue
		}
		if err := collectTargets(&sub, append(at[:len(at):len(at)], targetStep{name: name}), classify(name) == strong, depth+1, out); err != nil {
			return err
		}
	}
	if p.AdditionalProperties != nil && p.AdditionalProperties.Schema != nil {
		if err := collectTargets(p.AdditionalProperties.Schema, append(at[:len(at):len(at)], targetStep{anyKey: true}), strongName, depth+1, out); err != nil {
			return err
		}
	}
	if p.Items != nil {
		if p.Items.Schema == nil || len(p.Items.JSONSchemas) > 0 {
			return fail(stageCRDSchema)
		}
		return collectTargets(p.Items.Schema, append(at[:len(at):len(at)], targetStep{anyElem: true}), strongName, depth+1, out)
	}
	return nil
}

func isScalarSchema(p *apiextensionsv1.JSONSchemaProps) bool {
	if len(p.Properties) > 0 || p.Items != nil || p.AdditionalProperties != nil {
		return false
	}
	switch p.Type {
	case "string", "integer", "number", "boolean":
		return true
	case "":
		return p.Format == "password" || p.Format == "byte" || p.XIntOrString
	}
	return false
}

// applyTargets replaces every non-empty scalar at a target with a
// ClassSchema tag, except values under a kept path.
func (s *run) applyTargets(obj map[string]any, targets []target) {
	for _, t := range targets {
		s.applyTarget(obj, t, nil)
	}
}

func (s *run) applyTarget(v any, t target, at path) any {
	if len(t) == 0 {
		return s.tagScalar(v, at)
	}
	step := t[0]
	switch {
	case step.anyElem:
		if list, ok := v.([]any); ok {
			for i, c := range list {
				list[i] = s.applyTarget(c, t[1:], at.child(strconv.Itoa(i)))
			}
		}
	case step.anyKey:
		if m, ok := v.(map[string]any); ok {
			for k, c := range m {
				m[k] = s.applyTarget(c, t[1:], at.child(k))
			}
		}
	default:
		if m, ok := v.(map[string]any); ok {
			if c, ok := m[step.name]; ok {
				m[step.name] = s.applyTarget(c, t[1:], at.child(step.name))
			}
		}
	}
	return v
}

// tagScalar replaces a non-empty string or number with a ClassSchema tag.
func (s *run) tagScalar(v any, at path) any {
	if s.isKept(at) {
		return v
	}
	switch t := v.(type) {
	case string:
		if t != "" && !tagPattern.MatchString(t) {
			return s.tag(ClassSchema, t)
		}
	case int64, int32, int, float64, float32, json.Number:
		return s.tag(ClassSchema, numberText(t))
	}
	return v
}
