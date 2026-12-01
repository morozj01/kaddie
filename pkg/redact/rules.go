package redact

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"
)

// A rule is one step of a kind profile: a selector that finds nodes in the
// object and an action applied to each. A selector is a dotted path, where
// name[] iterates the list at name and * iterates a map's values:
// "status.nodes.*.outputs.parameters[]".
type rule struct {
	sel []segment
	do  action
}

type segmentKind int

const (
	segField segmentKind = iota
	segItems
	segValues
)

type segment struct {
	kind segmentKind
	name string
}

// action changes the node v found at at. A node is edited in place; an action
// that replaces a field does so on the map that holds it (see field).
type action func(s *run, v any, at path) error

// on builds a rule from a selector pattern. A malformed pattern is a
// programming error caught when the table is built.
func on(pattern string, do action) rule {
	var sel []segment
	for _, part := range strings.Split(pattern, ".") {
		if part == "*" {
			sel = append(sel, segment{kind: segValues})
			continue
		}
		name := strings.TrimSuffix(part, "[]")
		for strings.HasSuffix(name, "[]") {
			name = strings.TrimSuffix(name, "[]")
		}
		if name == "" {
			panic("redact: bad selector " + pattern)
		}
		sel = append(sel, segment{kind: segField, name: name})
		for rest := strings.TrimPrefix(part, name); rest != ""; rest = strings.TrimPrefix(rest, "[]") {
			if !strings.HasPrefix(rest, "[]") {
				panic("redact: bad selector " + pattern)
			}
			sel = append(sel, segment{kind: segItems})
		}
	}
	return rule{sel: sel, do: do}
}

func (r rule) apply(s *run, v any, at path) error {
	return descend(s, v, at, r.sel, r.do)
}

func descend(s *run, v any, at path, sel []segment, do action) error {
	if len(sel) == 0 {
		return do(s, v, at)
	}
	switch seg := sel[0]; seg.kind {
	case segField:
		if m, ok := v.(map[string]any); ok {
			if c, ok := m[seg.name]; ok {
				return descend(s, c, at.child(seg.name), sel[1:], do)
			}
		}
	case segItems:
		if list, ok := v.([]any); ok {
			for i, c := range list {
				if err := descend(s, c, at.child(strconv.Itoa(i)), sel[1:], do); err != nil {
					return err
				}
			}
		}
	case segValues:
		if m, ok := v.(map[string]any); ok {
			for k, c := range m {
				if err := descend(s, c, at.child(k), sel[1:], do); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// rules is a kind's profile, and the building block of shared shapes.
type rules []rule

func (rs rules) apply(s *run, v any, at path) error {
	for _, r := range rs {
		if err := r.apply(s, v, at); err != nil {
			return err
		}
	}
	return nil
}

func profileOf(parts ...rules) profile {
	var all rules
	for _, r := range parts {
		all = append(all, r...)
	}
	return func(s *run, obj map[string]any) error { return all.apply(s, obj, nil) }
}

// field replaces the value of one field of the map node with f's result.
func field(name string, f func(s *run, v any, at path) (any, error)) action {
	return func(s *run, v any, at path) error {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		c, ok := m[name]
		if !ok {
			return nil
		}
		nv, err := f(s, c, at.child(name))
		if err != nil {
			return err
		}
		m[name] = nv
		return nil
	}
}

// walkValue is "walk the subtree with the key rule on every map key".
func walkValue(s *run, v any, at path) (any, error) { return s.walk(v, at, ""), nil }

// keepValue marks a field a profile keeps.
func keepValue(s *run, v any, at path) (any, error) {
	s.keep(at)
	return v, nil
}

// parseWalk is "parse the embedded YAML string, walk it, re-serialize". A
// value that is already structured is walked as it is. The re-serialized
// text drops comments, which can hold credentials too. A string that doesn't
// parse (an ApplicationSet's unquoted {{name}} placeholder, tab indentation)
// is replaced whole by one ClassUnparsed tag, and the rest of the object is
// still returned.
func parseWalk(s *run, v any, at path) (any, error) {
	text, ok := v.(string)
	if !ok {
		return s.walk(v, at, ""), nil
	}
	if strings.TrimSpace(text) == "" {
		return text, nil
	}
	var doc any
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return s.tag(ClassUnparsed, text), nil
	}
	if doc == nil {
		return "", nil
	}
	out, err := yaml.Marshal(s.walk(doc, at, ""))
	if err != nil {
		return nil, fail(stageParse)
	}
	return string(out), nil
}

// nameValue applies the key rule to the value field of a list element with
// the element's nameKey field as the key. A structured value (a Tekton array
// or object param) is walked with that key.
func nameValue(nameKey string, class Class) action {
	return func(s *run, v any, at path) error {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		name, _ := m[nameKey].(string)
		switch value := m["value"].(type) {
		case nil:
		case string:
			m["value"] = s.keyRule(name, value, class)
		default:
			m["value"] = s.walk(value, at.child("value"), name)
		}
		return nil
	}
}

// envEntry is the env rule: value under the key rule with the env name, and
// valueFrom kept.
func envEntry(s *run, v any, at path) error {
	if err := nameValue("name", ClassEnv)(s, v, at); err != nil {
		return err
	}
	if m, ok := v.(map[string]any); ok {
		if _, ok := m["valueFrom"]; ok {
			s.keep(at.child("valueFrom"))
		}
	}
	return nil
}

// keyedValues applies the key rule to every string value of a map, with the
// map key as the key.
func keyedValues(class Class) action {
	return func(s *run, v any, _ path) error {
		if m, ok := v.(map[string]any); ok {
			for k, c := range m {
				if text, ok := c.(string); ok {
					m[k] = s.keyRule(k, text, class)
				}
			}
		}
		return nil
	}
}

// tagValues keeps a map's keys and replaces every value.
func tagValues(class Class) action { return tagMapValues(class, rawText) }

// tagBase64Values is tagValues for base64-encoded values (Secret data,
// ConfigMap binaryData): the tag hashes the decoded bytes, so the value gets
// the tag it gets in stringData, an env var or a log line.
func tagBase64Values(class Class) action { return tagMapValues(class, decodedText) }

func tagMapValues(class Class, raw func(any) string) action {
	return func(s *run, v any, _ path) error {
		if m, ok := v.(map[string]any); ok {
			for k, c := range m {
				if c != nil {
					m[k] = s.tag(class, raw(c))
				}
			}
		}
		return nil
	}
}

func decodedText(v any) string {
	if text, ok := v.(string); ok {
		if b, err := base64.StdEncoding.DecodeString(text); err == nil {
			return string(b)
		}
	}
	return rawText(v)
}

// tagFields replaces the named fields of a map node.
func tagFields(class Class, names ...string) action {
	return func(s *run, v any, _ path) error {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		for _, name := range names {
			if text, ok := m[name].(string); ok && text != "" && !tagPattern.MatchString(text) {
				m[name] = s.tag(class, text)
			}
		}
		return nil
	}
}

// tagURLFields replaces every url and apiURL string under the node, at any
// depth. A reference object under one of those names is left to the walker.
func tagURLFields(class Class) action {
	return func(s *run, v any, _ path) error {
		s.tagURLs(v, class)
		return nil
	}
}

func (s *run) tagURLs(v any, class Class) {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			if text, ok := c.(string); ok && (strings.EqualFold(k, "url") || strings.EqualFold(k, "apiURL")) {
				if text != "" && !tagPattern.MatchString(text) {
					t[k] = s.tag(class, text)
				}
				continue
			}
			s.tagURLs(c, class)
		}
	case []any:
		for _, c := range t {
			s.tagURLs(c, class)
		}
	}
}

// rawText is what a replaced value is hashed as.
func rawText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64, int64, json.Number:
		return numberText(t)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
