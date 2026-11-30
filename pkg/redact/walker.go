package redact

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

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
	if len(s.kept) == 0 {
		return false
	}
	var b strings.Builder
	for i, seg := range p {
		if i > 0 {
			b.WriteByte(0)
		}
		b.WriteString(seg)
		if s.kept[b.String()] {
			return true
		}
	}
	return false
}

// walk is step 4, the string walker. Every string leaf except a tag goes
// through the signatures, then, when it sits under a map key (directly, or as
// an element of a list under that key), through the key rule with that key
// (class ClassKey). Numbers under a strong key are tagged too. Kept values
// take the signatures only, and so do the name and key fields under a
// reference key. It returns v with its leaves replaced; maps and lists are
// updated in place.
func (s *run) walk(v any, at path, key string) any {
	switch t := v.(type) {
	case map[string]any:
		underReference := key != "" && classify(key) == reference
		for k, c := range t {
			ck := k
			if underReference && (k == "name" || k == "key") {
				ck = ""
			}
			t[k] = s.walk(c, at.child(k), ck)
		}
		return t
	case []any:
		for i, c := range t {
			t[i] = s.walk(c, at.child(strconv.Itoa(i)), key)
		}
		return t
	case string:
		if tagPattern.MatchString(t) {
			return t
		}
		if key == "" || s.isKept(at) {
			return s.signatures(t)
		}
		return s.keyRule(key, t, ClassKey)
	case int64, int32, int, float64, float32, json.Number:
		if key != "" && classify(key) == strong && !s.isKept(at) {
			return s.tag(ClassKey, numberText(t))
		}
	}
	return v
}

func numberText(n any) string {
	switch t := n.(type) {
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(t), 'f', -1, 32)
	default:
		return fmt.Sprint(t)
	}
}
