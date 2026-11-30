package redact_test

import (
	"context"
	"encoding/base64"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/morozj01/kaddie/pkg/redact"
)

// specKinds are the kinds of the base §10.3 profile table; each has a
// fixture in test/corpus/objects.
var specKinds = []schema.GroupKind{
	{Kind: "Secret"}, {Kind: "ConfigMap"},
	{Kind: "Pod"}, {Kind: "PodTemplate"}, {Kind: "ReplicationController"},
	{Group: "apps", Kind: "ReplicaSet"}, {Group: "apps", Kind: "Deployment"},
	{Group: "apps", Kind: "StatefulSet"}, {Group: "apps", Kind: "DaemonSet"},
	{Group: "batch", Kind: "Job"}, {Group: "batch", Kind: "CronJob"},
	{Group: "argoproj.io", Kind: "Rollout"}, {Group: "serving.knative.dev", Kind: "Service"},
	{Group: "argoproj.io", Kind: "Application"}, {Group: "argoproj.io", Kind: "ApplicationSet"},
	{Group: "argoproj.io", Kind: "Workflow"}, {Group: "argoproj.io", Kind: "WorkflowTemplate"},
	{Group: "argoproj.io", Kind: "ClusterWorkflowTemplate"}, {Group: "argoproj.io", Kind: "CronWorkflow"},
	{Group: "argoproj.io", Kind: "AnalysisTemplate"}, {Group: "argoproj.io", Kind: "ClusterAnalysisTemplate"},
	{Group: "helm.toolkit.fluxcd.io", Kind: "HelmRelease"}, {Group: "kustomize.toolkit.fluxcd.io", Kind: "Kustomization"},
	{Group: "tekton.dev", Kind: "PipelineRun"}, {Group: "tekton.dev", Kind: "TaskRun"},
	{Group: "keda.sh", Kind: "ScaledObject"}, {Group: "keda.sh", Kind: "ScaledJob"},
	{Group: "monitoring.coreos.com", Kind: "AlertmanagerConfig"},
	{Group: "opentelemetry.io", Kind: "OpenTelemetryCollector"},
	{Group: "grafana.integreatly.org", Kind: "GrafanaDatasource"},
	{Group: "external-secrets.io", Kind: "SecretStore"}, {Group: "external-secrets.io", Kind: "ClusterSecretStore"},
	{Group: "bitnami.com", Kind: "SealedSecret"},
	{Group: "rds.aws.upbound.io", Kind: "Instance"}, {Group: "s3.aws.crossplane.io", Kind: "Bucket"},
	{Group: "acme.cert-manager.io", Kind: "Challenge"},
}

// T32 (every profile): secrets planted in every profile's fields, and in the
// rules for every object, yield no survivors, and the fields that are not
// secrets come back unchanged.
func TestT32_EveryProfileKindHasAFixtureWithNoSurvivors(t *testing.T) {
	r := newRedactor(t, fixtureCRDs(t))
	fixtures := loadFixtures(t)
	byKind := map[schema.GroupKind]bool{}
	for _, f := range fixtures {
		byKind[f.gvk.GroupKind()] = true
		t.Run(f.name, func(t *testing.T) {
			if len(f.planted) == 0 && f.name != "sealedsecret" {
				t.Fatal("fixture plants no secret")
			}
			before := toJSON(t, f.obj)
			for _, s := range f.planted {
				if !strings.Contains(before, s) {
					t.Fatalf("planted secret %q is not in the input", s)
				}
			}
			out, err := r.RedactObject(ctx, f.gvk, f.obj)
			if err != nil {
				t.Fatal(err)
			}
			noSurvivors(t, f.planted, toJSON(t, out))
			for _, p := range f.keeps {
				want, ok := lookup(t, f.obj, p)
				if !ok {
					t.Errorf("keep path %s is not in the fixture", p)
					continue
				}
				got, ok := lookup(t, out, p)
				if !ok || !reflect.DeepEqual(got, want) {
					t.Errorf("%s = %v, want it unchanged: %v", p, got, want)
				}
			}
			if toJSON(t, f.obj) != before {
				t.Error("RedactObject modified its input")
			}
		})
	}
	for _, gk := range specKinds {
		if !byKind[gk] {
			t.Errorf("no fixture for %s", gk)
		}
		if !redact.HasProfile(gk) {
			t.Errorf("no profile for %s", gk)
		}
	}
	for _, gk := range redact.ProfileKinds() {
		if !byKind[gk] {
			t.Errorf("profile for %s has no fixture", gk)
		}
	}
}

func redactFixture(t *testing.T, name string) (fixture, map[string]any) {
	t.Helper()
	for _, f := range loadFixtures(t) {
		if f.name == name {
			out, err := newRedactor(t, fixtureCRDs(t)).RedactObject(ctx, f.gvk, f.obj)
			if err != nil {
				t.Fatal(err)
			}
			return f, out
		}
	}
	t.Fatalf("no fixture %s", name)
	return fixture{}, nil
}

func mustLookup(t *testing.T, obj any, path string) any {
	t.Helper()
	v, ok := lookup(t, obj, path)
	if !ok {
		t.Fatalf("%s is not in %v", path, obj)
	}
	return v
}

func TestT32_EveryObjectRules(t *testing.T) {
	_, out := redactFixture(t, "deployment")
	meta := out["metadata"].(map[string]any)
	if _, ok := meta["managedFields"]; ok {
		t.Error("managedFields kept")
	}
	ann := meta["annotations"].(map[string]any)
	if _, ok := ann["kubectl.kubernetes.io/last-applied-configuration"]; ok {
		t.Error("last-applied-configuration kept")
	}
	if got := ann["example.com/api-token"].(string); !strings.HasPrefix(got, "<redacted:annotation:") {
		t.Errorf("api-token annotation = %q, want an annotation tag", got)
	}
	if ann["owner"] != "sre" || ann["cert-manager.io/private-key-algorithm"] != "ECDSA" {
		t.Errorf("non-secret annotations changed: %v", ann)
	}

	obj := map[string]any{
		"kind": "Gizmo",
		"metadata": map[string]any{"annotations": map[string]any{
			"kapp.k14s.io/original":           "{\"data\":\"planted-secret-value\"}",
			"objectset.rio.cattle.io/applied": "planted-secret-value",
		}},
	}
	out, err := newRedactor(t, noCRDs).RedactObject(ctx, schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Gizmo"}, obj)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(toJSON(t, out), "planted-secret-value") {
		t.Errorf("an embedded manifest survived: %v", out)
	}
}

func TestT32_SecretKeepsItsKeysAndReplacesEveryValue(t *testing.T) {
	f, out := redactFixture(t, "secret")
	for _, field := range []string{"data", "stringData"} {
		in, got := f.obj[field].(map[string]any), out[field].(map[string]any)
		if len(got) != len(in) {
			t.Fatalf("%s keys = %v, want %v", field, got, in)
		}
		for k := range in {
			if v, _ := got[k].(string); !strings.HasPrefix(v, "<redacted:secret-data:") {
				t.Errorf("%s.%s = %q", field, k, v)
			}
		}
	}
}

func TestT32_SecretDataTagMatchesTheSameValueElsewhere(t *testing.T) {
	r := newRedactor(t, noCRDs)
	ctx := context.Background()
	secret, err := r.RedactObject(ctx, schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, map[string]any{
		"data":       map[string]any{"a": base64.StdEncoding.EncodeToString([]byte("hunter2-db-pass"))},
		"stringData": map[string]any{"b": "hunter2-db-pass"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pod, err := r.RedactObject(ctx, schema.GroupVersionKind{Version: "v1", Kind: "Pod"}, map[string]any{
		"spec": map[string]any{"containers": []any{map[string]any{
			"name": "app",
			"env":  []any{map[string]any{"name": "DB_PASSWORD", "value": "hunter2-db-pass"}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hmacOf := func(tag string) string { return tag[strings.LastIndex(tag, ":"):] }
	data := secret["data"].(map[string]any)["a"].(string)
	stringData := secret["stringData"].(map[string]any)["b"].(string)
	env := mustLookup(t, pod, "spec.containers[0].env[0].value").(string)
	if hmacOf(data) != hmacOf(stringData) || hmacOf(data) != hmacOf(env) {
		t.Errorf("one value, three HMACs: data %q, stringData %q, env %q", data, stringData, env)
	}
}

func TestT32_AKeyCannotForgeAKeptPath(t *testing.T) {
	r := newRedactor(t, noCRDs)
	out, err := r.RedactObject(context.Background(), schema.GroupVersionKind{Group: "bitnami.com", Version: "v1alpha1", Kind: "SealedSecret"}, map[string]any{
		"spec":                  map[string]any{"encryptedData": map[string]any{"password": "AgBy8sealed"}},
		"spec\x00encryptedData": map[string]any{"password": "forged-plain-value"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := toJSON(t, out); strings.Contains(got, "forged-plain-value") {
		t.Errorf("a key spelling a kept path took only the signatures: %s", got)
	}
}

func TestT32_ArrayParamValuesTakeTheKeyRule(t *testing.T) {
	r := newRedactor(t, noCRDs)
	out, err := r.RedactObject(context.Background(), schema.GroupVersionKind{Group: "tekton.dev", Version: "v1", Kind: "TaskRun"}, map[string]any{
		"spec": map[string]any{"params": []any{
			map[string]any{"name": "api-token", "value": []any{"tok-one-plain", "tok-two-plain"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := toJSON(t, out); strings.Contains(got, "plain") {
		t.Errorf("an array param value under a strong name survived: %s", got)
	}
}

func TestT32_ConfigMapPairsAreRedactedUnderTheKeyRule(t *testing.T) {
	_, out := redactFixture(t, "configmap")
	data := out["data"].(map[string]any)
	if got := data["credentials.json"].(string); !strings.HasPrefix(got, "<redacted:key:") {
		t.Errorf("credentials.json = %q, want a whole-value tag under the strong ConfigMap key", got)
	}
	env := data["app.env"].(string)
	for _, want := range []string{"LOG_LEVEL=info", "DB_PASSWORD=<redacted:key:", "export API_TOKEN=<redacted:key:", "DATABASE_URL=postgres://app:<redacted:uri-password:"} {
		if !strings.Contains(env, want) {
			t.Errorf("app.env lacks %q:\n%s", want, env)
		}
	}
	props := data["app.properties"].(string)
	for _, want := range []string{"server.port=8080", "db.password=<redacted:key:", "client.secret: <redacted:key:"} {
		if !strings.Contains(props, want) {
			t.Errorf("app.properties lacks %q:\n%s", want, props)
		}
	}
	if got := data["settings.json"].(string); !strings.Contains(got, `"timeout": "30s"`) || !strings.Contains(got, `"apiKey": "<redacted:key:`) {
		t.Errorf("settings.json = %s", got)
	}
	if got := out["binaryData"].(map[string]any)["blob"].(string); !strings.HasPrefix(got, "<redacted:binary-data:") {
		t.Errorf("binaryData.blob = %q", got)
	}
}

func TestT32_ContainerFlagsInBothForms(t *testing.T) {
	r := newRedactor(t, noCRDs)
	pod := func(args ...any) map[string]any {
		return map[string]any{"kind": "Pod", "spec": map[string]any{"containers": []any{
			map[string]any{"name": "c", "args": args},
		}}}
	}
	out, err := r.RedactObject(ctx, schema.GroupVersionKind{Version: "v1", Kind: "Pod"}, pod(
		"--password=eqform-secret", "--client-secret", "spaceform-secret", "-token=single-dash-secret",
		"--verbose", "--port=8080", "--name", "checkout", "--api-key", "-starts-with-dash",
	))
	if err != nil {
		t.Fatal(err)
	}
	args := mustLookup(t, out, "spec.containers[0].args").([]any)
	for i, secret := range []string{"eqform-secret", "", "spaceform-secret", "single-dash-secret", "", "", "", "", "", "starts-with-dash"} {
		if secret != "" && strings.Contains(args[i].(string), secret) {
			t.Errorf("args[%d] = %q keeps %q", i, args[i], secret)
		}
	}
	for i, want := range map[int]string{4: "--verbose", 5: "--port=8080", 6: "--name", 7: "checkout"} {
		if args[i] != want {
			t.Errorf("args[%d] = %q, want %q", i, args[i], want)
		}
	}
	if !strings.HasPrefix(args[0].(string), "--password=<redacted:flag:") {
		t.Errorf("args[0] = %q", args[0])
	}
}

func TestT32_NumbersUnderAStrongKeyAreRedacted(t *testing.T) {
	out, err := newRedactor(t, noCRDs).RedactObject(ctx, schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Gizmo"},
		map[string]any{"spec": map[string]any{"pin": int64(1), "password": int64(123456), "replicas": int64(3)}})
	if err != nil {
		t.Fatal(err)
	}
	spec := out["spec"].(map[string]any)
	if v, _ := spec["password"].(string); !strings.HasPrefix(v, "<redacted:key:") {
		t.Errorf("password = %v", spec["password"])
	}
	if spec["replicas"] != int64(3) || spec["pin"] != int64(1) {
		t.Errorf("non-secret numbers changed: %v", spec)
	}
}

func TestT32_OpenTelemetryConfigAsAMapIsWalked(t *testing.T) {
	out, err := newRedactor(t, noCRDs).RedactObject(ctx, schema.GroupVersionKind{Group: "opentelemetry.io", Version: "v1beta1", Kind: "OpenTelemetryCollector"},
		map[string]any{"spec": map[string]any{"config": map[string]any{
			"exporters": map[string]any{"otlp": map[string]any{"headers": map[string]any{"x-api-key": "planted-secret-value"}, "endpoint": "c:4317"}},
		}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(toJSON(t, out), "planted-secret-value") || mustLookup(t, out, "spec.config.exporters.otlp.endpoint") != "c:4317" {
		t.Errorf("got %v", out)
	}
}

func TestT32_UnparsableEmbeddedYAMLFailsTheRead(t *testing.T) {
	for _, tc := range []struct {
		gvk schema.GroupVersionKind
		obj map[string]any
	}{
		{
			schema.GroupVersionKind{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application"},
			map[string]any{"spec": map[string]any{"source": map[string]any{"helm": map[string]any{"values": "a: [unclosed planted-secret-value"}}}},
		},
		{
			schema.GroupVersionKind{Group: "opentelemetry.io", Version: "v1beta1", Kind: "OpenTelemetryCollector"},
			map[string]any{"spec": map[string]any{"config": "key: value: planted-secret-value: x"}},
		},
		{
			schema.GroupVersionKind{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease"},
			map[string]any{"spec": map[string]any{"postRenderers": []any{map[string]any{"kustomize": map[string]any{
				"patches": []any{map[string]any{"patch": "- op: [planted-secret-value"}},
			}}}}},
		},
	} {
		r := newRedactor(t, noCRDs)
		before := failures(t, r)
		got, err := r.RedactObject(ctx, tc.gvk, tc.obj)
		assertDropped(t, r, before, got, err)
	}
}
