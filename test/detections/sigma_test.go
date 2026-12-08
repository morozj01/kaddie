package detections

import (
	"encoding/json"
	"testing"
)

func rule(t *testing.T, detection string) *Rule {
	t.Helper()
	r, err := Parse([]byte("title: x\ndetection:\n" + detection))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func event(t *testing.T, doc string) map[string]any {
	t.Helper()
	var e map[string]any
	if err := json.Unmarshal([]byte(doc), &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestMatcher_FieldsModifiersAndConditions(t *testing.T) {
	e := event(t, `{"verb":"Create","user":{"username":"system:node:a"},"obj":{"subjects":[{"kind":"User","name":"x"},{"kind":"ServiceAccount","name":"kaddie-ui"}]},"uri":"/a?dryRun=All","empty":null}`)
	for name, tc := range map[string]struct {
		detection string
		want      bool
	}{
		"equality ignores case":                {"  s: {verb: create}\n  condition: s", true},
		"a list is any-of":                     {"  s: {verb: [delete, create]}\n  condition: s", true},
		"fields are all-of":                    {"  s: {verb: create, user.username: nobody}\n  condition: s", false},
		"startswith":                           {"  s: {user.username|startswith: 'system:node:'}\n  condition: s", true},
		"endswith":                             {"  s: {user.username|endswith: ':a'}\n  condition: s", true},
		"contains":                             {"  s: {uri|contains: dryrun=all}\n  condition: s", true},
		"re":                                   {"  s: {uri|re: 'dryRun=(All|None)$'}\n  condition: s", true},
		"an array's elements are alternatives": {"  s: {obj.subjects.name: kaddie-ui}\n  condition: s", true},
		"exists true":                          {"  s: {obj.subjects|exists: true}\n  condition: s", true},
		"exists false":                         {"  s: {user.groups|exists: false}\n  condition: s", true},
		"a null value matches an absent field": {"  s: {user.groups: null}\n  condition: s", true},
		"a list of maps is any-of":             {"  s:\n    - {verb: delete}\n    - {verb: create}\n  condition: s", true},
		"not":                                  {"  s: {verb: create}\n  f: {user.username|startswith: 'system:node:'}\n  condition: s and not f", false},
		"or and parentheses":                   {"  a: {verb: delete}\n  b: {verb: create}\n  c: {verb: patch}\n  condition: (a or b) and not c", true},
		"1 of":                                 {"  s_a: {verb: delete}\n  s_b: {verb: create}\n  condition: 1 of s_*", true},
		"all of":                               {"  s_a: {verb: delete}\n  s_b: {verb: create}\n  condition: all of s_*", false},
	} {
		if got := rule(t, tc.detection).Match(e); got != tc.want {
			t.Errorf("%s: matched %v, want %v", name, got, tc.want)
		}
	}
}

func TestMatcher_RefusesWhatIsOutsideTheSubset(t *testing.T) {
	for name, detection := range map[string]string{
		"an unknown modifier":      "  s: {verb|base64: x}\n  condition: s",
		"a keyword list":           "  s: [a, b]\n  condition: s",
		"no condition":             "  s: {verb: x}",
		"an unknown selection":     "  s: {verb: x}\n  condition: t",
		"a bad regular expression": "  s: {verb|re: '('}\n  condition: s",
		"a trailing token":         "  s: {verb: x}\n  condition: s s",
		"an unbalanced bracket":    "  s: {verb: x}\n  condition: (s",
		"a wildcard in the middle": "  s_a: {verb: x}\n  condition: 1 of s*a",
		"exists with a string":     "  s: {verb|exists: maybe}\n  condition: s",
	} {
		if _, err := Parse([]byte("title: x\ndetection:\n" + detection)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
