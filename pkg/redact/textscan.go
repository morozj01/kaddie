package redact

import (
	"regexp"
	"strings"
)

// Text that carries key/value pairs in a value: ConfigMap data, and the
// strings of a command line.
var (
	// lineKV is a .env or properties line, KEY=value or key: value, with an
	// optional YAML list dash or export.
	lineKV = regexp.MustCompile(`(?m)^([ \t]*(?:-[ \t]+)?(?:export[ \t]+)?)([A-Za-z0-9_][A-Za-z0-9_.\-/]*)([ \t]*[:=][ \t]*)([^\r\n]*)$`)
	// jsonKV is a "key": "value" pair anywhere in the text.
	jsonKV = regexp.MustCompile(`"((?:[^"\\]|\\.)+)"[ \t]*:[ \t]*"((?:[^"\\]|\\.)*)"`)

	flagEq   = regexp.MustCompile(`(^|[\s"'(;|&])(-{1,2}[A-Za-z][A-Za-z0-9_.-]+)=("[^"]*"|'[^']*'|[^\s"']+)`)
	flagSp   = regexp.MustCompile(`(^|\s)(--[A-Za-z][A-Za-z0-9_.-]+)(\s+)("[^"]*"|'[^']*'|[^\s"'-][^\s"']*)`)
	flagOnly = regexp.MustCompile(`^--[A-Za-z][A-Za-z0-9_.-]+$`)
)

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// keyValues applies the key rule to the value of every key/value pair in
// text, with the pair's key.
func (s *run) keyValues(text string, class Class) string {
	text = lineKV.ReplaceAllStringFunc(text, func(whole string) string {
		m := lineKV.FindStringSubmatch(whole)
		value := unquote(strings.TrimSpace(m[4]))
		out := s.keyRule(m[2], value, class)
		if out == value {
			return whole
		}
		return m[1] + m[2] + m[3] + out
	})
	return jsonKV.ReplaceAllStringFunc(text, func(whole string) string {
		m := jsonKV.FindStringSubmatch(whole)
		out := s.keyRule(m[1], m[2], class)
		if out == m[2] {
			return whole
		}
		return whole[:len(whole)-len(m[2])-1] + out + `"`
	})
}

// configValue is the ConfigMap data rule: the key rule with the ConfigMap
// key on the whole value, then the pairs inside it.
func (s *run) configValue(key, value string) string {
	out := s.keyRule(key, value, ClassKey)
	if tagPattern.MatchString(out) {
		return out
	}
	return s.keyValues(out, ClassKey)
}

// flags applies the key rule to the value of every --name=value, -name=value
// and --name value inside one string, with the flag name as the key.
// Single-letter flags aren't matched.
func (s *run) flags(text string) string {
	text = flagEq.ReplaceAllStringFunc(text, func(whole string) string {
		m := flagEq.FindStringSubmatch(whole)
		value := unquote(m[3])
		out := s.keyRule(strings.TrimLeft(m[2], "-"), value, ClassFlag)
		if out == value {
			return whole
		}
		return m[1] + m[2] + "=" + out
	})
	return flagSp.ReplaceAllStringFunc(text, func(whole string) string {
		m := flagSp.FindStringSubmatch(whole)
		value := unquote(m[4])
		out := s.keyRule(strings.TrimLeft(m[2], "-"), value, ClassFlag)
		if out == value {
			return whole
		}
		return m[1] + m[2] + m[3] + out
	})
}

// argv is the flag rule for a command or args list: each string for flags
// and key/value pairs inside it, and a bare --name followed by its value in
// the next element.
func (s *run) argv(v any) {
	list, ok := v.([]any)
	if !ok {
		return
	}
	for i := 0; i < len(list); i++ {
		text, ok := list[i].(string)
		if !ok {
			continue
		}
		text = s.keyValues(s.flags(text), ClassFlag)
		list[i] = text
		if !flagOnly.MatchString(text) || i+1 == len(list) {
			continue
		}
		name := strings.TrimLeft(text, "-")
		next, ok := list[i+1].(string)
		if !ok || strings.HasPrefix(next, "--") || strings.HasPrefix(next, "-") && classify(name) != strong {
			continue
		}
		list[i+1] = s.keyRule(name, next, ClassFlag)
	}
}
