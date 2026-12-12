package metrics_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/internal/kubetest"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/metrics"
)

const group = "metrics.k8s.io"

var (
	podMetricsT  = kubetest.Readable(group, "v1beta1", "pods", "PodMetrics", true)
	nodeMetricsT = kubetest.Readable(group, "v1beta1", "nodes", "NodeMetrics", false)
	corePodT     = kubetest.Readable("", "v1", "pods", "Pod", true)
)

func podMetrics(ns, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": group + "/v1beta1", "kind": "PodMetrics",
		"metadata":  map[string]any{"name": name, "namespace": ns, "creationTimestamp": "2026-12-05T12:00:00Z", "labels": map[string]any{"app": name}, "uid": "u"},
		"timestamp": "2026-12-05T12:00:00Z", "window": "15s",
		"containers": []any{map[string]any{"name": "app", "usage": map[string]any{"cpu": "12m", "memory": "34Mi"}}},
	}}
}

func nodeMetrics(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": group + "/v1beta1", "kind": "NodeMetrics",
		"metadata": map[string]any{"name": name}, "timestamp": "2026-12-05T12:00:00Z", "window": "15s",
		"usage": map[string]any{"cpu": "250m", "memory": "1Gi"},
	}}
}

type recorder struct {
	gvks  []schema.GroupVersionKind
	inner metrics.Redactor
}

func (r *recorder) RedactObject(ctx context.Context, gvk schema.GroupVersionKind, o map[string]any) (map[string]any, error) {
	r.gvks = append(r.gvks, gvk)
	return r.inner.RedactObject(ctx, gvk, o)
}

type rig struct {
	dyn   *dynamicfake.FakeDynamicClient
	types *kubetest.Types
	red   *recorder
}

func newRig(t *testing.T, objs ...*unstructured.Unstructured) *rig {
	t.Helper()
	// The fake client's own seeding guesses "podmetrics" for the resource.
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		podMetricsT.GVR(): "PodMetricsList", nodeMetricsT.GVR(): "NodeMetricsList",
	})
	for _, o := range objs {
		gvr := podMetricsT.GVR()
		if o.GetKind() == "NodeMetrics" {
			gvr = nodeMetricsT.GVR()
		}
		if _, err := dyn.Resource(gvr).Namespace(o.GetNamespace()).Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return &rig{dyn: dyn, types: kubetest.NewTypes(podMetricsT, nodeMetricsT, corePodT), red: &recorder{inner: kubetest.Redactor(t)}}
}

func (r *rig) run(args string) (catalog.Result, error) {
	return kubetest.Run(metrics.Tools(metrics.Deps{Dynamic: r.dyn, Types: r.types, Redactor: r.red}), "get_metrics", args)
}

func TestGetMetrics_OnePod(t *testing.T) {
	r := newRig(t, podMetrics("shop", "web-1"), podMetrics("shop", "web-2"))
	res, err := r.run(`{"kind":"Pod","namespace":"shop","name":"web-1"}`)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatal(err)
	}
	md := out["metadata"].(map[string]any)
	if out["kind"] != "PodMetrics" || out["apiVersion"] != "metrics.k8s.io/v1beta1" || md["name"] != "web-1" || out["window"] != "15s" {
		t.Errorf("content = %s", res.Content)
	}
	if _, ok := md["labels"]; ok || md["uid"] != nil {
		t.Errorf("labels or uid leaked into %s", res.Content)
	}
	if !strings.Contains(res.Content, `"cpu":"12m"`) || !strings.Contains(res.Content, `"memory":"34Mi"`) {
		t.Errorf("usage missing from %s", res.Content)
	}
	if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[shop]" || len(res.Objects) != 0 {
		t.Errorf("attribution = %+v", res.Attribution)
	}
	if len(r.red.gvks) != 1 || r.red.gvks[0] != (schema.GroupVersionKind{Group: group, Version: "v1beta1", Kind: "PodMetrics"}) {
		t.Errorf("redacted as %+v", r.red.gvks)
	}
}

func TestGetMetrics_AListIsSortedAndCappedAt100(t *testing.T) {
	var objs []*unstructured.Unstructured
	for i := 150; i > 0; i-- {
		objs = append(objs, podMetrics("shop", fmt.Sprintf("web-%03d", i)))
	}
	res, err := newRig(t, objs...).run(`{"kind":"pods","namespace":"shop"}`)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Kind    string `json:"kind"`
		Items   []struct{ Metadata struct{ Name string } }
		Omitted int
	}
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatal(err)
	}
	if out.Kind != "PodMetricsList" || len(out.Items) != metrics.MaxItems || out.Omitted != 50 {
		t.Fatalf("kind %s, %d items, %d omitted", out.Kind, len(out.Items), out.Omitted)
	}
	if out.Items[0].Metadata.Name != "web-001" || out.Items[99].Metadata.Name != "web-100" {
		t.Errorf("window = %s .. %s", out.Items[0].Metadata.Name, out.Items[99].Metadata.Name)
	}
}

func TestGetMetrics_PodsAcrossNamespacesAreClusterWide(t *testing.T) {
	res, err := newRig(t, podMetrics("a", "x"), podMetrics("b", "y")).run(`{"kind":"Pod"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !res.ClusterWide || len(res.Namespaces) != 0 || strings.Count(res.Content, `"namespace"`) != 2 {
		t.Errorf("attribution %+v, content %s", res.Attribution, res.Content)
	}
}

func TestGetMetrics_Nodes(t *testing.T) {
	r := newRig(t, nodeMetrics("node-a"), nodeMetrics("node-b"))
	res, err := r.run(`{"kind":"Node","name":"node-a"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, `"cpu":"250m"`) || res.ClusterWide || len(res.Namespaces) != 0 {
		t.Errorf("content %s, attribution %+v", res.Content, res.Attribution)
	}
	res, err = r.run(`{"kind":"nodes"}`)
	if err != nil || strings.Count(res.Content, `"name"`) != 2 || res.ClusterWide {
		t.Errorf("list: %s, err %v", res.Content, err)
	}
}

func TestGetMetrics_ArgumentRules(t *testing.T) {
	r := newRig(t)
	for name, args := range map[string]string{
		"a kind that isn't Pod or Node":    `{"kind":"Deployment"}`,
		"a node with a namespace":          `{"kind":"Node","namespace":"shop"}`,
		"a pod's name without a namespace": `{"kind":"Pod","name":"web-1"}`,
		"an unknown argument":              `{"kind":"Pod","limit":5}`,
	} {
		if _, err := r.run(args); kubetest.Reason(err) != "InvalidArguments" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestGetMetrics_NoMetricsServer(t *testing.T) {
	r := newRig(t)
	r.types = kubetest.NewTypes(corePodT) // metrics.k8s.io isn't served
	_, err := r.run(`{"kind":"Pod","namespace":"shop"}`)
	if kubetest.Reason(err) != "SourceUnavailable" || !strings.Contains(err.Error(), "metrics-server") {
		t.Errorf("err = %v, want SourceUnavailable naming the metrics-server", err)
	}
}

func TestGetMetrics_ForbiddenReads(t *testing.T) {
	t.Run("a type the read role doesn't cover", func(t *testing.T) {
		r := newRig(t)
		r.types.SetStatus(group, "PodMetrics", "type-only")
		if _, err := r.run(`{"kind":"Pod","namespace":"shop"}`); kubetest.Reason(err) != "Forbidden" {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a 403 from the API server flips the type", func(t *testing.T) {
		r := newRig(t)
		r.dyn.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, kubetest.Forbidden(group, "pods")
		})
		if _, err := r.run(`{"kind":"Pod","namespace":"shop"}`); kubetest.Reason(err) != "Forbidden" {
			t.Fatalf("err = %v", err)
		}
		if len(r.types.DeniedTypes) != 1 || r.types.DeniedTypes[0].Group != group {
			t.Errorf("denied = %+v", r.types.DeniedTypes)
		}
	})
	t.Run("an unavailable metrics API is SourceUnavailable", func(t *testing.T) {
		r := newRig(t)
		r.dyn.PrependReactor("get", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrorsUnavailable()
		})
		if _, err := r.run(`{"kind":"Pod","namespace":"shop","name":"x"}`); kubetest.Reason(err) != "SourceUnavailable" {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("no such pod", func(t *testing.T) {
		if _, err := newRig(t).run(`{"kind":"Pod","namespace":"shop","name":"nope"}`); kubetest.Reason(err) != "NotFound" {
			t.Errorf("err = %v", err)
		}
	})
}

func TestGetMetrics_RedactionFailureDropsTheResult(t *testing.T) {
	r := newRig(t, podMetrics("shop", "web-1"))
	r.red = &recorder{inner: failer{}}
	res, err := r.run(`{"kind":"Pod","namespace":"shop"}`)
	if err == nil || !strings.Contains(err.Error(), redact.ErrRedactionFailed.Error()) || res.Content != "" {
		t.Errorf("content %q, err %v", res.Content, err)
	}
}

type failer struct{}

func (failer) RedactObject(context.Context, schema.GroupVersionKind, map[string]any) (map[string]any, error) {
	return nil, redact.ErrRedactionFailed
}

func apierrorsUnavailable() error { return apierrors.NewServiceUnavailable("the metrics API is down") }
