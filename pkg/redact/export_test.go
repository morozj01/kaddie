package redact

import "k8s.io/apimachinery/pkg/runtime/schema"

// ProfileKinds lists the kinds the compiled-in profile table covers.
func ProfileKinds() []schema.GroupKind {
	kinds := make([]schema.GroupKind, 0, len(profiles))
	for gk := range profiles {
		kinds = append(kinds, gk)
	}
	return kinds
}

// HasProfile reports whether gk gets a kind profile.
func HasProfile(gk schema.GroupKind) bool {
	_, ok := profileFor(gk)
	return ok
}
