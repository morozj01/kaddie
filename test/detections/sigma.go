// Package detections holds a matcher for the small Sigma subset the rules in
// deploy/detections/sigma use, and the tests that run every rule against real
// events captured from a kind cluster.
//
// The subset: a selection is a map of field names (dotted paths into the
// event, with an arrays' elements matched as alternatives) to a value or a
// list of values, or a list of such maps. A field takes one modifier at most:
// contains, startswith, endswith, re or exists. Matching ignores case, as Sigma
// does. A condition combines selection names with and, or, not, parentheses,
// `1 of name*` and `all of name*`.
package detections

import (
	"fmt"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

// Rule is the part of a Sigma rule the matcher and the tests read.
type Rule struct {
	Title       string   `json:"title"`
	ID          string   `json:"id"`
	Status      string   `json:"status"`
	Description string   `json:"description"`
	References  []string `json:"references"`
	Tags        []string `json:"tags"`
	LogSource   struct {
		Product string `json:"product"`
		Service string `json:"service"`
	} `json:"logsource"`
	Detection      map[string]any `json:"detection"`
	FalsePositives []string       `json:"falsepositives"`
	Level          string         `json:"level"`

	selections map[string]selection
	cond       expr
}

// Parse reads a rule and compiles its detection, failing on anything outside
// the subset.
func Parse(raw []byte) (*Rule, error) {
	var r Rule
	if err := yaml.UnmarshalStrict(raw, &r); err != nil {
		return nil, err
	}
	r.selections = map[string]selection{}
	var condition string
	for name, v := range r.Detection {
		if name == "condition" {
			c, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("condition must be a string")
			}
			condition = c
			continue
		}
		sel, err := compileSelection(name, v)
		if err != nil {
			return nil, err
		}
		r.selections[name] = sel
	}
	if condition == "" {
		return nil, fmt.Errorf("no condition")
	}
	var err error
	if r.cond, err = parseCondition(condition, r.selections); err != nil {
		return nil, fmt.Errorf("condition %q: %w", condition, err)
	}
	return &r, nil
}

// Match reports whether the event satisfies the rule's condition.
func (r *Rule) Match(event map[string]any) bool { return r.cond.eval(event, r.selections) }

type selection []map[string][]fieldMatcher // alternatives of conjunctions

type fieldMatcher struct {
	path   []string
	mod    string
	values []any
	res    []*regexp.Regexp
}

func compileSelection(name string, v any) (selection, error) {
	var maps []any
	switch x := v.(type) {
	case map[string]any:
		maps = []any{x}
	case []any:
		maps = x
	default:
		return nil, fmt.Errorf("selection %s must be a map or a list of maps", name)
	}
	var sel selection
	for _, m := range maps {
		mm, ok := m.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("selection %s: keyword lists are outside the supported subset", name)
		}
		conj := map[string][]fieldMatcher{}
		for key, raw := range mm {
			field, mod, _ := strings.Cut(key, "|")
			switch mod {
			case "", "contains", "startswith", "endswith", "re", "exists":
			default:
				return nil, fmt.Errorf("selection %s: modifier %q is outside the supported subset", name, mod)
			}
			fm := fieldMatcher{path: strings.Split(field, "."), mod: mod}
			switch x := raw.(type) {
			case []any:
				fm.values = x
			default:
				fm.values = []any{x}
			}
			if mod == "re" {
				for _, v := range fm.values {
					re, err := regexp.Compile("(?i)" + fmt.Sprint(v))
					if err != nil {
						return nil, fmt.Errorf("selection %s: %w", name, err)
					}
					fm.res = append(fm.res, re)
				}
			}
			if mod == "exists" {
				if _, ok := fm.values[0].(bool); !ok || len(fm.values) != 1 {
					return nil, fmt.Errorf("selection %s: %s|exists takes true or false", name, field)
				}
			}
			conj[key] = append(conj[key], fm)
		}
		sel = append(sel, conj)
	}
	return sel, nil
}

func (s selection) match(event map[string]any) bool {
	for _, conj := range s {
		all := true
		for _, fms := range conj {
			for _, fm := range fms {
				if !fm.match(event) {
					all = false
				}
			}
		}
		if all {
			return true
		}
	}
	return false
}

// lookup returns every value at the path; an array on the way contributes its
// elements.
func lookup(v any, path []string) []any {
	if len(path) == 0 {
		if arr, ok := v.([]any); ok {
			var out []any
			for _, e := range arr {
				out = append(out, lookup(e, nil)...)
			}
			return out
		}
		return []any{v}
	}
	switch x := v.(type) {
	case map[string]any:
		child, ok := x[path[0]]
		if !ok {
			return nil
		}
		return lookup(child, path[1:])
	case []any:
		var out []any
		for _, e := range x {
			out = append(out, lookup(e, path)...)
		}
		return out
	}
	return nil
}

func (fm fieldMatcher) match(event map[string]any) bool {
	got := lookup(event, fm.path)
	if fm.mod == "exists" {
		return (len(got) > 0) == fm.values[0].(bool)
	}
	for _, g := range got {
		if g == nil {
			continue
		}
		gs := strings.ToLower(fmt.Sprint(g))
		for i, want := range fm.values {
			if want == nil {
				continue
			}
			ws := strings.ToLower(fmt.Sprint(want))
			var ok bool
			switch fm.mod {
			case "":
				ok = gs == ws
			case "contains":
				ok = strings.Contains(gs, ws)
			case "startswith":
				ok = strings.HasPrefix(gs, ws)
			case "endswith":
				ok = strings.HasSuffix(gs, ws)
			case "re":
				ok = fm.res[i].MatchString(fmt.Sprint(g))
			}
			if ok {
				return true
			}
		}
	}
	// A null value in the rule matches an absent field.
	for _, want := range fm.values {
		if want == nil && len(got) == 0 && fm.mod == "" {
			return true
		}
	}
	return false
}

type expr interface {
	eval(event map[string]any, sels map[string]selection) bool
}

type (
	andExpr  struct{ l, r expr }
	orExpr   struct{ l, r expr }
	notExpr  struct{ e expr }
	nameExpr string
	ofExpr   struct {
		all    bool
		prefix string
	}
)

func (e andExpr) eval(ev map[string]any, s map[string]selection) bool {
	return e.l.eval(ev, s) && e.r.eval(ev, s)
}
func (e orExpr) eval(ev map[string]any, s map[string]selection) bool {
	return e.l.eval(ev, s) || e.r.eval(ev, s)
}
func (e notExpr) eval(ev map[string]any, s map[string]selection) bool { return !e.e.eval(ev, s) }
func (e nameExpr) eval(ev map[string]any, s map[string]selection) bool {
	return s[string(e)].match(ev)
}

func (e ofExpr) eval(ev map[string]any, s map[string]selection) bool {
	n, hit := 0, 0
	for name, sel := range s {
		if strings.HasPrefix(name, e.prefix) {
			n++
			if sel.match(ev) {
				hit++
			}
		}
	}
	if e.all {
		return n > 0 && hit == n
	}
	return hit > 0
}

func parseCondition(c string, sels map[string]selection) (expr, error) {
	p := &condParser{toks: strings.Fields(strings.NewReplacer("(", " ( ", ")", " ) ").Replace(c)), sels: sels}
	e, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.pos != len(p.toks) {
		return nil, fmt.Errorf("unexpected %q", p.toks[p.pos])
	}
	return e, nil
}

type condParser struct {
	toks []string
	pos  int
	sels map[string]selection
}

func (p *condParser) peek() string {
	if p.pos < len(p.toks) {
		return p.toks[p.pos]
	}
	return ""
}

func (p *condParser) or() (expr, error) {
	l, err := p.and()
	for err == nil && p.peek() == "or" {
		p.pos++
		var r expr
		if r, err = p.and(); err == nil {
			l = orExpr{l, r}
		}
	}
	return l, err
}

func (p *condParser) and() (expr, error) {
	l, err := p.not()
	for err == nil && p.peek() == "and" {
		p.pos++
		var r expr
		if r, err = p.not(); err == nil {
			l = andExpr{l, r}
		}
	}
	return l, err
}

func (p *condParser) not() (expr, error) {
	if p.peek() == "not" {
		p.pos++
		e, err := p.not()
		return notExpr{e}, err
	}
	return p.atom()
}

func (p *condParser) atom() (expr, error) {
	t := p.peek()
	p.pos++
	switch {
	case t == "":
		return nil, fmt.Errorf("unexpected end")
	case t == "(":
		e, err := p.or()
		if err != nil {
			return nil, err
		}
		if p.peek() != ")" {
			return nil, fmt.Errorf("missing )")
		}
		p.pos++
		return e, nil
	case t == "1" || t == "all":
		if p.peek() != "of" && t == "1" || t == "all" && p.peek() != "of" {
			return nil, fmt.Errorf("expected of after %s", t)
		}
		p.pos++
		pat := p.peek()
		p.pos++
		prefix, ok := strings.CutSuffix(pat, "*")
		if !ok || prefix == "" {
			return nil, fmt.Errorf("%q: only name* patterns are supported", pat)
		}
		return ofExpr{all: t == "all", prefix: prefix}, nil
	}
	if _, ok := p.sels[t]; !ok {
		return nil, fmt.Errorf("no selection named %q", t)
	}
	return nameExpr(t), nil
}
