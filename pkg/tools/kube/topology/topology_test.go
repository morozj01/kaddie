package topology_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/internal/kubetest"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/topology"
)

var (
	typeList = []discovery.Type{
		kubetest.Readable("apps", "v1", "deployments", "Deployment", true),
		kubetest.Readable("apps", "v1", "statefulsets", "StatefulSet", true),
		kubetest.Readable("apps", "v1", "daemonsets", "DaemonSet", true),
		kubetest.Readable("batch", "v1", "cronjobs", "CronJob", true),
		kubetest.Readable("batch", "v1", "jobs", "Job", true),
		kubetest.Readable("apps", "v1", "replicasets", "ReplicaSet", true),
		kubetest.Readable("", "v1", "pods", "Pod", true),
		kubetest.Readable("", "v1", "services", "Service", true),
		kubetest.Readable("discovery.k8s.io", "v1", "endpointslices", "EndpointSlice", true),
	}
	listKinds = func() map[schema.GroupVersionResource]string {
		m := map[schema.GroupVersionResource]string{}
		for _, t := range typeList {
			m[t.GVR()] = t.Kind + "List"
		}
		return m
	}()
)

func obj(apiVersion, kind, name string, owner *[2]string, extra map[string]any) *unstructured.Unstructured {
	md := map[string]any{"name": name, "namespace": "shop"}
	if owner != nil {
		md["ownerReferences"] = []any{map[string]any{"apiVersion": "v1", "kind": owner[0], "name": owner[1], "controller": true}}
	}
	o := map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": md}
	for k, v := range extra {
		o[k] = v
	}
	return &unstructured.Unstructured{Object: o}
}

func pod(name string, owner *[2]string, phase string, ready bool, restarts int64, waiting string) *unstructured.Unstructured {
	state := map[string]any{"running": map[string]any{}}
	if waiting != "" {
		state = map[string]any{"waiting": map[string]any{"reason": waiting}}
	}
	return obj("v1", "Pod", name, owner, map[string]any{
		"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}},
		"status": map[string]any{"phase": phase, "containerStatuses": []any{
			map[string]any{"name": "app", "ready": ready, "restartCount": restarts, "state": state},
		}},
	})
}

func slice(name, svc string, endpoints ...any) *unstructured.Unstructured {
	o := obj("discovery.k8s.io/v1", "EndpointSlice", name, nil, map[string]any{"endpoints": endpoints})
	o.SetLabels(map[string]string{"kubernetes.io/service-name": svc})
	return o
}

func endpoint(kind, name string, ready any) map[string]any {
	ep := map[string]any{"targetRef": map[string]any{"kind": kind, "name": name}}
	if ready != nil {
		ep["conditions"] = map[string]any{"ready": ready}
	}
	return ep
}

func deployment(name string, replicas, ready int64) *unstructured.Unstructured {
	return obj("apps/v1", "Deployment", name, nil, map[string]any{
		"spec": map[string]any{"replicas": replicas}, "status": map[string]any{"readyReplicas": ready},
	})
}

func replicaSet(name string, owner *[2]string, replicas, ready int64) *unstructured.Unstructured {
	return obj("apps/v1", "ReplicaSet", name, owner, map[string]any{
		"spec": map[string]any{"replicas": replicas}, "status": map[string]any{"readyReplicas": ready},
	})
}

type rig struct {
	dyn   *dynamicfake.FakeDynamicClient
	types *kubetest.Types
	red   topology.TextRedactor
}

func newRig(t *testing.T, objs ...runtime.Object) *rig {
	t.Helper()
	return &rig{
		dyn:   dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objs...),
		types: kubetest.NewTypes(typeList...),
		red:   kubetest.Redactor(t),
	}
}

func (r *rig) run(args string) (catalog.Result, error) {
	return kubetest.Run(topology.Tools(topology.Deps{Dynamic: r.dyn, Types: r.types, Redactor: r.red}), "get_topology", args)
}

func (r *rig) result(t *testing.T) (topology.Result, string) {
	t.Helper()
	res, err := r.run(`{"namespace":"shop"}`)
	if err != nil {
		t.Fatal(err)
	}
	var out topology.Result
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatalf("%v\n%s", err, res.Content)
	}
	return out, res.Content
}

func dump(n *topology.Node, depth int) string {
	s := strings.Repeat("  ", depth) + n.Kind + "/" + n.Name
	if n.State != "" {
		s += " [" + n.State + "]"
	}
	if n.OwnedBy != nil {
		s += " owned by " + n.OwnedBy.Kind + "/" + n.OwnedBy.Name
	}
	s += "\n"
	for _, c := range n.Children {
		s += dump(c, depth+1)
	}
	return s
}

func tree(out topology.Result) string {
	var s string
	for _, n := range out.Roots {
		s += dump(n, 0)
	}
	return s
}

func TestGetTopology_OwnerTreeAndServiceGraph(t *testing.T) {
	web := &[2]string{"Deployment", "web"}
	webRS := &[2]string{"ReplicaSet", "web-7d9"}
	r := newRig(t,
		deployment("web", 2, 1),
		replicaSet("web-7d9", web, 2, 1),
		pod("web-7d9-b", webRS, "Running", false, 5, "CrashLoopBackOff"),
		pod("web-7d9-a", webRS, "Running", true, 0, ""),
		obj("apps/v1", "StatefulSet", "db", nil, map[string]any{"spec": map[string]any{"replicas": int64(1)}, "status": map[string]any{"readyReplicas": int64(1)}}),
		pod("db-0", &[2]string{"StatefulSet", "db"}, "Running", true, 0, ""),
		obj("batch/v1", "Job", "migrate", &[2]string{"CronJob", "nightly"}, map[string]any{"status": map[string]any{"succeeded": int64(1)}}),
		obj("batch/v1", "CronJob", "nightly", nil, map[string]any{"spec": map[string]any{"suspend": true}}),
		pod("standalone", nil, "Succeeded", false, 0, ""),
		pod("static", &[2]string{"Node", "node-a"}, "Running", true, 0, ""),
		obj("v1", "Service", "web", nil, map[string]any{"spec": map[string]any{"type": "ClusterIP"}}),
		obj("v1", "Service", "headless", nil, nil),
		slice("web-xyz", "web", endpoint("Pod", "web-7d9-b", false), endpoint("Pod", "web-7d9-a", nil), endpoint("Node", "node-a", true)),
		slice("web-abc", "web", endpoint("Pod", "web-7d9-a", true)),
		slice("other-1", "gone", endpoint("Pod", "x", true)),
	)
	out, _ := r.result(t)

	wantTree := `Deployment/web [1/2 ready]
  ReplicaSet/web-7d9 [1/2 ready]
    Pod/web-7d9-a [Running, 1/1 ready]
    Pod/web-7d9-b [Running, 0/1 ready, 5 restarts, CrashLoopBackOff]
StatefulSet/db [1/1 ready]
  Pod/db-0 [Running, 1/1 ready]
CronJob/nightly [suspended]
  Job/migrate [0 active, 1 succeeded, 0 failed]
Pod/standalone [Succeeded, 0/1 ready]
Pod/static [Running, 1/1 ready] owned by Node/node-a
`
	if got := tree(out); got != wantTree {
		t.Errorf("owner tree:\n%s\nwant:\n%s", got, wantTree)
	}
	if len(out.Services) != 2 || out.Services[0].Name != "headless" || out.Services[1].Name != "web" {
		t.Fatalf("services = %+v", out.Services)
	}
	if h := out.Services[0]; h.EndpointSlices == nil || len(h.EndpointSlices) != 0 {
		t.Errorf("a service with no slice must have an empty list, got %#v", h.EndpointSlices)
	}
	web1 := out.Services[1]
	if web1.Type != "ClusterIP" || len(web1.EndpointSlices) != 2 || web1.EndpointSlices[0].Name != "web-abc" {
		t.Fatalf("web = %+v", web1)
	}
	want := []topology.SlicePodRef{{Name: "web-7d9-a", Ready: true}, {Name: "web-7d9-b", Ready: false}}
	got := web1.EndpointSlices[1]
	if fmt.Sprint(got.Pods) != fmt.Sprint(want) || got.OtherEndpoints != 1 {
		t.Errorf("slice web-xyz = %+v, want pods %v and one other endpoint", got, want)
	}
	if len(out.Unreadable) != 0 || len(out.Partial) != 0 {
		t.Errorf("unreadable %v partial %v", out.Unreadable, out.Partial)
	}
}

func TestGetTopology_ResultIsTheSameWhateverOrderTheAPIReturns(t *testing.T) {
	a := newRig(t, pod("p1", nil, "Running", true, 0, ""), pod("p2", nil, "Running", true, 0, ""), obj("v1", "Service", "s1", nil, nil), obj("v1", "Service", "s2", nil, nil))
	b := newRig(t, pod("p2", nil, "Running", true, 0, ""), pod("p1", nil, "Running", true, 0, ""), obj("v1", "Service", "s2", nil, nil), obj("v1", "Service", "s1", nil, nil))
	_, ca := a.result(t)
	_, cb := b.result(t)
	if ca != cb {
		t.Errorf("results differ:\n%s\n%s", ca, cb)
	}
}

func TestGetTopology_OwnerLoopsDontHangOrVanish(t *testing.T) {
	r := newRig(t,
		obj("apps/v1", "ReplicaSet", "rs", &[2]string{"Pod", "p"}, nil),
		obj("v1", "Pod", "p", &[2]string{"ReplicaSet", "rs"}, nil),
		obj("v1", "Pod", "self", &[2]string{"Pod", "self"}, nil),
	)
	out, content := r.result(t)
	for _, name := range []string{"Pod/p", "ReplicaSet/rs", "Pod/self"} {
		if !strings.Contains(tree(out), name) {
			t.Errorf("%s is missing from\n%s", name, tree(out))
		}
	}
	if len(content) > 4096 {
		t.Errorf("a loop made the result %d bytes", len(content))
	}
}

func TestGetTopology_KindsThatArentReadableAreNamedAndLeftOut(t *testing.T) {
	r := newRig(t, deployment("web", 1, 1), pod("web-1", &[2]string{"Deployment", "web"}, "Running", true, 0, ""), obj("v1", "Service", "web", nil, nil))
	r.types.SetStatus("batch", "CronJob", discovery.TypeOnly)
	r.types.SetStatus("discovery.k8s.io", "EndpointSlice", discovery.TypeOnly)
	r.types = r.types.Without("apps", "DaemonSet") // a cluster without one
	out, _ := r.result(t)
	if fmt.Sprint(out.Unreadable) != "[batch CronJob discovery.k8s.io EndpointSlice apps DaemonSet]" && fmt.Sprint(out.Unreadable) != "[apps DaemonSet batch CronJob discovery.k8s.io EndpointSlice]" {
		t.Errorf("unreadable = %v", out.Unreadable)
	}
	if !strings.Contains(tree(out), "Pod/web-1") || len(out.Services) != 1 {
		t.Errorf("what is readable is missing:\n%s", tree(out))
	}
}

func TestGetTopology_NothingReadableIsForbidden(t *testing.T) {
	r := newRig(t)
	r.types = kubetest.NewTypes()
	if _, err := r.run(`{"namespace":"shop"}`); kubetest.Reason(err) != "Forbidden" {
		t.Errorf("err = %v, want Forbidden", err)
	}
}

func TestGetTopology_A403FromTheAPIServerIsForbiddenAndFlipsTheType(t *testing.T) {
	r := newRig(t, pod("p", nil, "Running", true, 0, ""))
	r.dyn.PrependReactor("list", "replicasets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, kubetest.Forbidden("apps", "replicasets")
	})
	if _, err := r.run(`{"namespace":"shop"}`); kubetest.Reason(err) != "Forbidden" {
		t.Fatalf("err = %v", err)
	}
	if len(r.types.DeniedTypes) != 1 || r.types.DeniedTypes[0].Kind != "ReplicaSet" {
		t.Errorf("denied = %+v", r.types.DeniedTypes)
	}
}

func TestGetTopology_AListThatHasMoreMakesTheGraphPartialAndSaysSo(t *testing.T) {
	r := newRig(t, pod("p", nil, "Running", true, 0, ""))
	r.dyn.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*pod("p", nil, "Running", true, 0, "")}}
		list.SetContinue("more")
		return true, list, nil
	})
	out, _ := r.result(t)
	if fmt.Sprint(out.Partial) != "[Pod: more than 500 exist]" || !strings.Contains(tree(out), "Pod/p") {
		t.Errorf("partial = %v, tree:\n%s", out.Partial, tree(out))
	}
}

func TestGetTopology_AttributionIsTheNamespace(t *testing.T) {
	res, err := newRig(t, pod("p", nil, "Running", true, 0, "")).run(`{"namespace":"shop"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[shop]" || len(res.Objects) != 0 || res.Objects == nil {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

// T32 (topology): the one free-text field of the result is a container's
// waiting reason, which the pod's writer controls.
func TestT32_PlantedSecretsInTheTopologyNeverLeave(t *testing.T) {
	r := newRig(t, pod("web-1", nil, "Running", false, 1, "Err "+kubetest.Token+" postgres://u:"+kubetest.URIPassword+"@h/db"))
	_, content := r.result(t)
	if leaks := kubetest.Leaks(content); len(leaks) > 0 {
		t.Errorf("planted secrets in the result: %q\n%s", leaks, content)
	}
	if !strings.Contains(content, "<redacted:") {
		t.Errorf("no tag in\n%s", content)
	}
}

func TestGetTopology_RedactionFailureDropsTheGraph(t *testing.T) {
	r := newRig(t, pod("web-1", nil, "Running", true, 0, ""))
	r.red = failer{}
	res, err := r.run(`{"namespace":"shop"}`)
	if err == nil || !strings.Contains(err.Error(), redact.ErrRedactionFailed.Error()) || res.Content != "" {
		t.Errorf("content %q, err %v", res.Content, err)
	}
}

type failer struct{}

func (failer) RedactText(context.Context, string) (string, error) {
	return "", redact.ErrRedactionFailed
}

func TestGetTopology_NamespaceIsRequiredAndValidated(t *testing.T) {
	r := newRig(t)
	for _, a := range []string{`{}`, `{"namespace":""}`, `{"namespace":"A_B"}`, `{"namespace":"shop","kind":"Pod"}`} {
		if _, err := r.run(a); kubetest.Reason(err) != "InvalidArguments" {
			t.Errorf("%s: err = %v", a, err)
		}
	}
}

func TestGetTopology_AnEmptyNamespaceHasEmptyListsNotNull(t *testing.T) {
	res, err := newRig(t).run(`{"namespace":"empty"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Content, "null") {
		t.Errorf("content: %s", res.Content)
	}
}
