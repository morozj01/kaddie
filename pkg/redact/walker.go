package redact

import "strings"

// path is a concrete location in an object: map keys, and list indexes as
// their decimal text.
type path []string

func (p path) child(k string) path { return append(p[:len(p):len(p)], k) }

// String renders p for the kept set. NUL can't occur in a Kubernetes field
// name or map key, so keys holding dots or slashes stay unambiguous.
func (p path) String() string { return strings.Join(p, "\x00") }

// keep marks the value at p as kept by a profile.
func (s *run) keep(p path) { s.kept[p.String()] = true }

// isKept reports whether p or an ancestor of p is kept.
func (s *run) isKept(p path) bool {
	panic("unimplemented")
}

// walk is step 4, the string walker. Every string leaf except a tag goes
// through the signatures, then, when it sits under a map key (directly, or as
// an element of a list under that key), through the key rule with that key
// (class ClassKey). Numbers under a strong key are tagged too. Kept values
// take the signatures only, and so do the name and key fields under a
// reference key. It returns v with its leaves replaced; maps and lists are
// updated in place.
func (s *run) walk(v any, at path, key string) any {
	panic("unimplemented")
}
