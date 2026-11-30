package redact

import (
	"context"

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

// schemaTargets returns the targets for gvk, from the cache while the CRD's
// resourceVersion is unchanged. A kind no CRD serves has none. A CRD that
// can't be read, has no schema for gvk.Version, or whose schema can't be
// walked fails the read (stageCRDRead, stageCRDSchema).
func (r *Redactor) schemaTargets(ctx context.Context, gvk schema.GroupVersionKind) ([]target, error) {
	panic("unimplemented")
}

// targetsOf walks an openAPIV3Schema. Descriptions aren't inspected, a
// reference-field property is never a target, and a subtree under
// x-kubernetes-preserve-unknown-fields with no properties yields none (the
// walker covers it).
func targetsOf(props *apiextensionsv1.JSONSchemaProps) []target {
	panic("unimplemented")
}

// applyTargets replaces every non-empty scalar at a target with a
// ClassSchema tag, except values under a kept path.
func (s *run) applyTargets(obj map[string]any, targets []target) {
	panic("unimplemented")
}
