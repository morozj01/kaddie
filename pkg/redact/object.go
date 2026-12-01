package redact

import (
	"context"
	"strings"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// lastAppliedAnnotations embed an earlier manifest whole; they are dropped.
var lastAppliedAnnotations = []string{
	"kubectl.kubernetes.io/last-applied-configuration",
	"kapp.k14s.io/original",
	"objectset.rio.cattle.io/applied",
}

// redactObject runs the four steps of base §10.3 on a deep copy of obj: the
// rules for every object, the kind profile, the schema targets for a custom
// resource, then the string walker.
func (r *Redactor) redactObject(ctx context.Context, s *run, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error) {
	out := runtime.DeepCopyJSON(obj)
	s.everyObject(out)
	if p, ok := profileFor(gvk.GroupKind()); ok {
		if err := p(s, out); err != nil {
			return nil, err
		}
	}
	targets, err := r.schemaTargets(ctx, gvk)
	if err != nil {
		return nil, err
	}
	s.applyTargets(out, targets)
	s.walk(out, nil, "")
	return out, nil
}

// everyObject is step 1: drop metadata.managedFields and the
// lastAppliedAnnotations, and apply the key rule to every other annotation
// with the annotation's name (class ClassAnnotation). The name is the part
// after the last /, so a prefix such as cert-manager.io/ isn't read as a
// term. The annotations are then kept, so the walker doesn't apply the key
// rule again with the whole key.
func (s *run) everyObject(obj map[string]any) {
	meta, ok := obj["metadata"].(map[string]any)
	if !ok {
		return
	}
	delete(meta, "managedFields")
	annotations, ok := meta["annotations"].(map[string]any)
	if !ok {
		return
	}
	for _, k := range lastAppliedAnnotations {
		delete(annotations, k)
	}
	for k, v := range annotations {
		if text, ok := v.(string); ok {
			annotations[k] = s.keyRule(k[strings.LastIndex(k, "/")+1:], text, ClassAnnotation)
		}
	}
	s.keep(path{"metadata", "annotations"})
}
