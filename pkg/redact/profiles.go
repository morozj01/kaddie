package redact

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// profile is step 2 for one kind: the built-in rules of base §10.3. It
// replaces values in obj, marks kept fields with s.keep, and returns an error
// (a stageParse failure) only when an embedded document it must parse, such
// as Argo CD helm.values, doesn't parse.
type profile func(s *run, obj map[string]any) error

// profiles is the compiled-in table, one entry per kind of base §10.3. No
// configuration adds, removes or changes an entry.
var profiles = map[schema.GroupKind]profile{
	// TODO(T3.2): Secret, ConfigMap, every pod-spec kind, Argo CD, Argo
	// Workflows, Argo Rollouts, Knative Service, Flux, Tekton, KEDA,
	// AlertmanagerConfig, OpenTelemetryCollector, GrafanaDatasource,
	// SecretStore and ClusterSecretStore, SealedSecret, cert-manager
	// Challenge.
}

// crossplaneGroupSuffixes mark Crossplane managed resources, which share one
// profile whatever their kind.
var crossplaneGroupSuffixes = []string{".crossplane.io", ".upbound.io"}

// profileFor returns the profile for gk, if the table has one.
func profileFor(gk schema.GroupKind) (profile, bool) {
	if p, ok := profiles[gk]; ok {
		return p, true
	}
	for _, suffix := range crossplaneGroupSuffixes {
		if strings.HasSuffix(gk.Group, suffix) {
			return crossplaneManaged, true
		}
	}
	return nil, false
}

// crossplaneManaged walks spec.forProvider and status.atProvider with the key
// rule on every map key.
func crossplaneManaged(s *run, obj map[string]any) error {
	panic("unimplemented")
}
