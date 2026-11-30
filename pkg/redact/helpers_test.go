package redact_test

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	"github.com/morozj01/kaddie/pkg/redact"
)

var testKey = []byte("0123456789abcdef0123456789abcdef-test-key")

// crdFunc is a CRDSource made from a function.
type crdFunc func(ctx context.Context, gk schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error)

func (f crdFunc) CRD(ctx context.Context, gk schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
	return f(ctx, gk)
}

// noCRDs serves no CRD: every kind is a built-in or aggregated one.
var noCRDs = crdFunc(func(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
	return nil, nil
})

func newRedactor(t *testing.T, crds redact.CRDSource) *redact.Redactor {
	t.Helper()
	return newRedactorWith(t, redact.Config{Key: testKey, CRDs: crds})
}

func newRedactorWith(t *testing.T, cfg redact.Config) *redact.Redactor {
	t.Helper()
	r, err := redact.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// failures reads kaddie_tools_redaction_failures_total.
func failures(t *testing.T, r *redact.Redactor) float64 {
	t.Helper()
	for _, c := range r.Collectors() {
		if testutil.CollectAndCount(c, "kaddie_tools_redaction_failures_total") == 1 {
			return testutil.ToFloat64(c)
		}
	}
	t.Fatal("redaction failures counter not exposed")
	return 0
}

// redactions reads kaddie_tools_redactions_total for one class.
func redactions(t *testing.T, r *redact.Redactor, class redact.Class) float64 {
	t.Helper()
	for _, c := range r.Collectors() {
		if vec, ok := c.(*prometheus.CounterVec); ok {
			return testutil.ToFloat64(vec.WithLabelValues(string(class)))
		}
	}
	t.Fatal("redactions counter not exposed")
	return 0
}

func repoPath(elem ...string) string {
	return filepath.Join(append([]string{"..", "..", "test", "corpus"}, elem...)...)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func listFiles(t *testing.T, dir, suffix string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*"+suffix))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no %s files in %s: %v", suffix, dir, err)
	}
	return paths
}

// Corpus templates. A secrets entry or object fixture holds random spans as
// {{charset:n}}, expanded with a RNG seeded from the file name, so a run
// always plants the same values and no realistic-looking token is committed.
var spanTemplate = regexp.MustCompile(`\{\{([a-z0-9]+):(\d+)\}\}`)

const (
	lower  = "abcdefghijklmnopqrstuvwxyz"
	upper  = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	digits = "0123456789"
)

var charsets = map[string]string{
	"alnum":       lower + upper + digits,
	"hex":         "0123456789abcdef",
	"b64":         lower + upper + digits + "+/",
	"b64url":      lower + upper + digits + "-_",
	"upper":       upper,
	"upperdigits": upper + digits,
	"digits":      digits,
	"lower":       lower,
}

func seededRNG(name string) *rand.Rand {
	h := fnv.New64a()
	h.Write([]byte(name))
	return rand.New(rand.NewPCG(h.Sum64(), 0x6b616464))
}

// expand returns text with every template replaced by random characters, and
// the replacements: the planted secrets.
func expand(t *testing.T, rng *rand.Rand, text string) (string, []string) {
	t.Helper()
	var planted []string
	out := spanTemplate.ReplaceAllStringFunc(text, func(m string) string {
		parts := spanTemplate.FindStringSubmatch(m)
		set, ok := charsets[parts[1]]
		if !ok {
			t.Fatalf("unknown charset %q", parts[1])
		}
		n, _ := strconv.Atoi(parts[2])
		b := make([]byte, n)
		for i := range b {
			b[i] = set[rng.IntN(len(set))]
		}
		planted = append(planted, string(b))
		return string(b)
	})
	return out, planted
}

// entries splits a corpus file: entries are separated by blank lines, and
// lines starting with # are comments.
func entries(text string) []string {
	var out, cur []string
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.Join(cur, "\n"))
			cur = nil
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "#"):
		case strings.TrimSpace(line) == "":
			flush()
		default:
			cur = append(cur, line)
		}
	}
	flush()
	return out
}

func noSurvivors(t *testing.T, planted []string, output string) {
	t.Helper()
	for _, s := range planted {
		if strings.Contains(output, s) {
			t.Errorf("planted secret %q survived in:\n%s", s, output)
		}
	}
}

// Object fixtures: test/corpus/objects/<name>.yaml is an object with
// templates in its secret positions, and "# keep: <path>" header lines naming
// fields that must come back unchanged. <name>.crd.yaml is a CRD the
// fixtures' CRDSource serves.
type fixture struct {
	name    string
	gvk     schema.GroupVersionKind
	obj     map[string]any
	planted []string
	keeps   []string
}

func loadFixtures(t *testing.T) []fixture {
	t.Helper()
	var out []fixture
	for _, p := range listFiles(t, repoPath("objects"), ".yaml") {
		if strings.HasSuffix(p, ".crd.yaml") {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(p), ".yaml")
		raw := readFile(t, p)
		text, planted := expand(t, seededRNG(name), raw)
		var keeps []string
		for _, line := range strings.Split(text, "\n") {
			if rest, ok := strings.CutPrefix(line, "# keep: "); ok {
				keeps = append(keeps, strings.TrimSpace(rest))
			}
		}
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(text), &obj); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		gv, err := schema.ParseGroupVersion(obj["apiVersion"].(string))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, fixture{
			name: name, gvk: gv.WithKind(obj["kind"].(string)), obj: obj, planted: planted, keeps: keeps,
		})
	}
	return out
}

// fixtureCRDs serves the *.crd.yaml fixtures.
func fixtureCRDs(t *testing.T) redact.CRDSource {
	t.Helper()
	byKind := map[schema.GroupKind]*apiextensionsv1.CustomResourceDefinition{}
	for _, p := range listFiles(t, repoPath("objects"), ".crd.yaml") {
		var crd apiextensionsv1.CustomResourceDefinition
		if err := yaml.Unmarshal([]byte(readFile(t, p)), &crd); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		byKind[schema.GroupKind{Group: crd.Spec.Group, Kind: crd.Spec.Names.Kind}] = &crd
	}
	return crdFunc(func(_ context.Context, gk schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
		return byKind[gk], nil
	})
}

// lookup follows a keep path: name, .name, [0] and ["key"] steps.
func lookup(t *testing.T, root any, path string) (any, bool) {
	t.Helper()
	cur := root
	for rest := path; rest != ""; {
		var key string
		var index = -1
		switch {
		case strings.HasPrefix(rest, `["`):
			end := strings.Index(rest, `"]`)
			if end < 0 {
				t.Fatalf("bad keep path %q", path)
			}
			key, rest = rest[2:end], rest[end+2:]
		case strings.HasPrefix(rest, "["):
			end := strings.Index(rest, "]")
			n, err := strconv.Atoi(rest[1:end])
			if end < 0 || err != nil {
				t.Fatalf("bad keep path %q", path)
			}
			index, rest = n, rest[end+1:]
		default:
			rest = strings.TrimPrefix(rest, ".")
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			key, rest = rest[:end], rest[end:]
		}
		if index >= 0 {
			list, ok := cur.([]any)
			if !ok || index >= len(list) {
				return nil, false
			}
			cur = list[index]
			continue
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[key]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func deepCopy(obj map[string]any) map[string]any { return runtime.DeepCopyJSON(obj) }

var ctx = context.Background()

const shortTimeout = 100 * time.Millisecond
