//go:build envtest

package envtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// Secrets planted where a read tool returns text. Each is matched by a
// signature of base §10.3.
const (
	plantedURIPassword = "s3cr3tP4ssw0rdValue"
	plantedBearer      = "Zm9vYmFyLWJlYXJlci10b2tlbi12YWx1ZQ"
	plantedPEMBody     = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQDplantedkeymaterial"
	plantedText        = "connecting to postgres://app:" + plantedURIPassword + "@db:5432/orders\n" +
		"deploy key " + plantedToken + "\n" +
		"Authorization: Bearer " + plantedBearer + "\n" +
		"-----BEGIN PRIVATE KEY-----\n" + plantedPEMBody + "\n-----END PRIVATE KEY-----\n"
)

var plantedSecrets = []string{plantedToken, plantedURIPassword, plantedBearer, plantedPEMBody}

func leaks(text string) []string {
	var found []string
	for _, s := range plantedSecrets {
		if strings.Contains(text, s) {
			found = append(found, s)
		}
	}
	return found
}

// grantReads is the stand-in kaddie-agent-read role with extra rules, put
// back to readRules when the test ends.
func grantReads(t *testing.T, extra ...rbacv1.PolicyRule) {
	t.Helper()
	clusterRole(t, agentReadRole, append(readRules(), extra...))
	t.Cleanup(func() { clusterRole(t, agentReadRole, readRules()) })
}

func rule(group string, verbs []string, resources ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: resources, Verbs: verbs}
}

var readVerbs = []string{"get", "list", "watch"}

// fakeKubelet answers /containerLogs the way a kubelet does, so the API
// server's pods/log has a node to ask. envtest has no kubelet. It honours
// limitBytes and records every request it gets.
type fakeKubelet struct {
	srv  *httptest.Server
	mu   sync.Mutex
	body string
	reqs []kubeletRequest
}

type kubeletRequest struct {
	path  string
	query url.Values
}

func (k *fakeKubelet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	k.reqs = append(k.reqs, kubeletRequest{r.URL.Path, r.URL.Query()})
	body := k.body
	k.mu.Unlock()
	if !strings.HasPrefix(r.URL.Path, "/containerLogs/") {
		http.NotFound(w, r)
		return
	}
	if n, err := strconv.Atoi(r.URL.Query().Get("limitBytes")); err == nil && n > 0 && len(body) > n {
		body = body[:n]
	}
	_, _ = io.WriteString(w, body)
}

func (k *fakeKubelet) setBody(s string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.body = s
}

func (k *fakeKubelet) last(t *testing.T) kubeletRequest {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.reqs) == 0 {
		t.Fatal("the kubelet got no request")
	}
	return k.reqs[len(k.reqs)-1]
}

// startKubelet runs a fake kubelet and a Node whose status points at it.
func startKubelet(t *testing.T, node string) *fakeKubelet {
	t.Helper()
	k := &fakeKubelet{}
	k.srv = httptest.NewTLSServer(k)
	t.Cleanup(k.srv.Close)
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node}}
	upsert(t, n, nil)
	n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "127.0.0.1"}}
	n.Status.DaemonEndpoints.KubeletEndpoint.Port = int32(k.srv.Listener.Addr().(*net.TCPAddr).Port)
	if err := k8s.Status().Update(ctx, n); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8s.Delete(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node}}) })
	return k
}

func createPod(t *testing.T, ns, name, node string, owner *metav1.OwnerReference, labels map[string]string) {
	t.Helper()
	ensureNamespace(t, ns)
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Spec:       corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "app", Image: "example.invalid/app"}}},
	}
	if owner != nil {
		p.OwnerReferences = []metav1.OwnerReference{*owner}
	}
	upsert(t, p, nil)
}

func createEvent(t *testing.T, ns, name, pod, message string, at time.Time) {
	t.Helper()
	upsert(t, &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: ns},
		InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Name: pod, Namespace: ns},
		Type:           corev1.EventTypeWarning, Reason: "BackOff", Message: message, Count: 1,
		FirstTimestamp: metav1.NewTime(at), LastTimestamp: metav1.NewTime(at),
		Source: corev1.EventSource{Component: "kubelet"},
	}, nil)
}

// counterValue reads a counter that has no labels.
func counterValue(t *testing.T, r *toolsRig, name string) float64 {
	t.Helper()
	families, err := r.app.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var total float64
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			total += m.GetCounter().GetValue()
		}
	}
	return total
}

func counterLabelValue(t *testing.T, r *toolsRig, name, label, value string) float64 {
	t.Helper()
	families, err := r.app.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == label && l.GetValue() == value {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func (r *toolsRig) waitReadable(t *testing.T, refs ...string) {
	t.Helper()
	for _, ref := range refs {
		r.waitStatus(t, ref, "readable")
	}
}

// TestTools_T32_PlantedSecretsInPodLogsAndEventsNeverLeave is the kaddie-tools
// half of T32 for logs and events (the LLM half is T5.5 and the e2e run).
// The pod's log comes from a fake kubelet behind the real API server's
// pods/log, so the limits are checked on the request the API server forwards.
func TestTools_T32_PlantedSecretsInPodLogsAndEventsNeverLeave(t *testing.T) {
	r := newToolsRig(t)
	grantReads(t, rule("", readVerbs, "events"), rule("", []string{"get"}, "pods/log"))
	r.waitReadable(t, "pods.", "events.")
	kubelet := startKubelet(t, "kt-node-a")
	createPod(t, "reads-a", "web-1", "kt-node-a", nil, nil)
	kubelet.setBody("starting\n" + plantedText + "ready\n")

	t.Run("pod logs", func(t *testing.T) {
		res := r.mustCall(t, "get_pod_logs", `{"namespace":"reads-a","pod":"web-1"}`)
		if l := leaks(res.Content); len(l) > 0 {
			t.Fatalf("planted secrets in the logs: %q\n%s", l, res.Content)
		}
		for _, want := range []string{"starting\n", "connecting to postgres://app:<redacted:uri-password:", "<redacted:pem:", "ready\n"} {
			if !strings.Contains(res.Content, want) {
				t.Errorf("the log lacks %q:\n%s", want, res.Content)
			}
		}
		if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[reads-a]" || len(res.Objects) != 1 ||
			res.Objects[0].Kind != "Pod" || res.Objects[0].Name != "web-1" || res.Objects[0].Namespace != "reads-a" {
			t.Errorf("attribution = %+v", res.Attribution)
		}
		req := kubelet.last(t)
		if req.path != "/containerLogs/reads-a/web-1/app" || req.query.Get("tailLines") != "200" || req.query.Get("limitBytes") != "65536" {
			t.Errorf("the API server forwarded %s?%s", req.path, req.query.Encode())
		}
	})

	t.Run("the arguments reach the kubelet", func(t *testing.T) {
		r.mustCall(t, "get_pod_logs", `{"namespace":"reads-a","pod":"web-1","container":"app","tailLines":500,"sinceSeconds":30,"previous":true}`)
		q := kubelet.last(t).query
		if q.Get("tailLines") != "500" || q.Get("sinceSeconds") != "30" || q.Get("previous") != "true" || q.Get("limitBytes") != "65536" {
			t.Errorf("query = %s", q.Encode())
		}
	})

	t.Run("tailLines over 500 never reaches the cluster", func(t *testing.T) {
		before := len(kubelet.reqs)
		if _, e := r.call("get_pod_logs", `{"namespace":"reads-a","pod":"web-1","tailLines":501}`); e == nil || e.Reason != api.ReasonInvalidArguments {
			t.Errorf("tailLines 501: %v", e)
		}
		if len(kubelet.reqs) != before {
			t.Error("the kubelet was asked")
		}
	})

	t.Run("a log longer than maxResultBytes comes back whole lines within it", func(t *testing.T) {
		kubelet.setBody(strings.Repeat("a log line of some length\n", 8000)) // 208 KB
		res := r.mustCall(t, "get_pod_logs", `{"namespace":"reads-a","pod":"web-1"}`)
		head, body, _ := strings.Cut(res.Content, "\n")
		if len(res.Content) > 64<<10 || res.Truncated || !strings.Contains(head, "newest lines may be missing") ||
			len(body) == 0 || len(body)%len("a log line of some length\n") != 0 {
			t.Errorf("%d bytes, truncated %v, head %q", len(res.Content), res.Truncated, head)
		}
	})

	t.Run("a pod that doesn't exist is NotFound", func(t *testing.T) {
		if _, e := r.call("get_pod_logs", `{"namespace":"reads-a","pod":"nope"}`); e == nil || e.Reason != api.ReasonNotFound {
			t.Errorf("err = %v", e)
		}
	})

	t.Run("events", func(t *testing.T) {
		createEvent(t, "reads-a", "web-1.planted", "web-1", plantedText, time.Now())
		res := r.mustCall(t, "get_events", `{"kind":"Pod","namespace":"reads-a","name":"web-1"}`)
		if l := leaks(res.Content); len(l) > 0 {
			t.Fatalf("planted secrets in the events: %q\n%s", l, res.Content)
		}
		if !strings.Contains(res.Content, "<redacted:") || !strings.Contains(res.Content, "BackOff") {
			t.Errorf("events:\n%s", res.Content)
		}
		if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[reads-a]" || len(res.Objects) != 1 || res.Objects[0].Name != "web-1" {
			t.Errorf("attribution = %+v", res.Attribution)
		}
	})

	t.Run("at most 100 events, the newest", func(t *testing.T) {
		createPod(t, "reads-a", "noisy", "kt-node-a", nil, nil)
		base := time.Now().Add(-time.Hour).Truncate(time.Second)
		for i := 0; i < 120; i++ {
			createEvent(t, "reads-a", fmt.Sprintf("noisy.%03d", i), "noisy", fmt.Sprintf("message %03d", i), base.Add(time.Duration(i)*time.Second))
		}
		res := r.mustCall(t, "get_events", `{"kind":"Pod","namespace":"reads-a","name":"noisy"}`)
		var out struct {
			Events  []struct{ Message string }
			Omitted int
		}
		if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Events) != 100 || out.Omitted != 20 || out.Events[0].Message != "message 020" || out.Events[99].Message != "message 119" {
			t.Errorf("%d events, %d omitted, window %q .. %q", len(out.Events), out.Omitted, out.Events[0].Message, out.Events[len(out.Events)-1].Message)
		}
	})

	t.Run("nothing planted reaches kaddie-tools' log", func(t *testing.T) {
		if l := leaks(r.logs.String()); len(l) > 0 {
			t.Errorf("planted secrets in the log: %q", l)
		}
	})
}

func TestTools_AForbiddenReadIsReportedAndCounted(t *testing.T) {
	// pods and events are readable, pods/log is not: the API server's own 403.
	r := newToolsRig(t)
	grantReads(t, rule("", readVerbs, "events"))
	r.waitReadable(t, "pods.", "events.")
	createPod(t, "reads-b", "web-1", "", nil, nil)

	before := counterValue(t, r, "kaddie_agent_reads_forbidden_total")
	_, e := r.call("get_pod_logs", `{"namespace":"reads-b","pod":"web-1"}`)
	if e == nil || e.Reason != api.ReasonForbidden || e.Retryable {
		t.Fatalf("get_pod_logs without pods/log: %v, want Forbidden", e)
	}
	if got := counterValue(t, r, "kaddie_agent_reads_forbidden_total"); got != before+1 {
		t.Errorf("kaddie_agent_reads_forbidden_total = %v, want %v", got, before+1)
	}
	if got := counterLabelValue(t, r, "kaddie_agent_reads_forbidden_total", "resource", "pods/log"); got != 1 {
		t.Errorf("kaddie_agent_reads_forbidden_total{resource=\"pods/log\"} = %v, want 1", got)
	}
	if !strings.Contains(r.logs.String(), `"event":"read.forbidden"`) {
		t.Error("no read.forbidden audit line")
	}
	// The refusal says nothing about pods, which are still readable.
	if _, e := r.call("get_events", `{"kind":"Pod","namespace":"reads-b","name":"web-1"}`); e != nil {
		t.Errorf("get_events after the pods/log refusal: %v", e)
	}

	// Taking events away is refused too, before or at the API server.
	clusterRole(t, agentReadRole, readRules())
	eventually(t, "events are refused", func() error {
		_, e := r.call("get_events", `{"kind":"Pod","namespace":"reads-b","name":"web-1"}`)
		if e == nil {
			return errors.New("no error")
		}
		if e.Reason != api.ReasonForbidden {
			return fmt.Errorf("got %w", e)
		}
		return nil
	})
	if got := counterValue(t, r, "kaddie_agent_reads_forbidden_total"); got < before+2 {
		t.Errorf("kaddie_agent_reads_forbidden_total = %v after a second refusal, want at least %v", got, before+2)
	}
}

func TestTools_Topology_OwnerTreeAndServices(t *testing.T) {
	r := newToolsRig(t)
	grantReads(t,
		rule("apps", readVerbs, "replicasets"),
		rule("", readVerbs, "services"),
		rule("discovery.k8s.io", readVerbs, "endpointslices"),
	)
	r.waitReadable(t, "pods.", "replicasets.apps", "services.", "endpointslices.discovery.k8s.io")

	const ns = "reads-topo"
	ensureNamespace(t, ns)
	lbl := map[string]string{"app": "web"}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptrTo(int32(2)), Selector: &metav1.LabelSelector{MatchLabels: lbl},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lbl}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "example.invalid/app"}}}},
		},
	}
	upsert(t, dep, nil)
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "web-7d9", Namespace: ns, OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: dep.UID, Controller: ptrTo(true)}}},
		Spec:       appsv1.ReplicaSetSpec{Replicas: ptrTo(int32(2)), Selector: &metav1.LabelSelector{MatchLabels: lbl}, Template: dep.Spec.Template},
	}
	upsert(t, rs, nil)
	owner := &metav1.OwnerReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-7d9", UID: rs.UID, Controller: ptrTo(true)}
	createPod(t, ns, "web-7d9-a", "", owner, lbl)
	createPod(t, ns, "web-7d9-b", "", owner, lbl)
	createPod(t, ns, "loner", "", nil, nil)
	upsert(t, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns},
		Spec:       corev1.ServiceSpec{Selector: lbl, Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(8080)}}},
	}, nil)
	ready, notReady := true, false
	upsert(t, &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Name: "web-abc", Namespace: ns, Labels: map[string]string{"kubernetes.io/service-name": "web"}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{
			{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}, TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: "web-7d9-a", Namespace: ns}},
			{Addresses: []string{"10.0.0.2"}, Conditions: discoveryv1.EndpointConditions{Ready: &notReady}, TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: "web-7d9-b", Namespace: ns}},
		},
	}, nil)

	res := r.mustCall(t, "get_topology", `{"namespace":"`+ns+`"}`)
	var out struct {
		Roots []struct {
			Kind, Name string
			Children   []struct {
				Kind, Name string
				Children   []struct{ Kind, Name, State string }
			}
		}
		Services []struct {
			Name           string
			EndpointSlices []struct {
				Name string
				Pods []struct {
					Name  string
					Ready bool
				}
			}
		}
		Unreadable []string
	}
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatalf("%v\n%s", err, res.Content)
	}
	if len(out.Roots) != 2 || out.Roots[0].Kind != "Deployment" || out.Roots[1].Name != "loner" {
		t.Fatalf("roots:\n%s", res.Content)
	}
	rsNode := out.Roots[0].Children
	if len(rsNode) != 1 || rsNode[0].Name != "web-7d9" || len(rsNode[0].Children) != 2 || rsNode[0].Children[0].Name != "web-7d9-a" {
		t.Errorf("the owner chain Deployment, ReplicaSet, Pods is wrong:\n%s", res.Content)
	}
	if len(out.Services) != 1 || len(out.Services[0].EndpointSlices) != 1 || len(out.Services[0].EndpointSlices[0].Pods) != 2 ||
		!out.Services[0].EndpointSlices[0].Pods[0].Ready || out.Services[0].EndpointSlices[0].Pods[1].Ready {
		t.Errorf("Service, EndpointSlice, Pod relations:\n%s", res.Content)
	}
	// StatefulSets, DaemonSets, Jobs and CronJobs aren't in the stand-in role.
	if !strings.Contains(strings.Join(out.Unreadable, ","), "apps StatefulSet") || !strings.Contains(strings.Join(out.Unreadable, ","), "batch Job") {
		t.Errorf("unreadable = %v", out.Unreadable)
	}
	if res.ClusterWide || fmt.Sprint(res.Namespaces) != "["+ns+"]" || len(res.Objects) != 0 {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

func TestTools_MetricsAndProtectionsAndCatalogOrder(t *testing.T) {
	r := newToolsRig(t)

	t.Run("no metrics-server in the cluster is SourceUnavailable", func(t *testing.T) {
		_, e := r.call("get_metrics", `{"kind":"Pod","namespace":"reads-a"}`)
		if e == nil || e.Reason != api.ReasonSourceUnavailable || !e.Retryable || !strings.Contains(e.Message, "metrics-server") {
			t.Errorf("get_metrics: %v", e)
		}
	})

	t.Run("get_protections is the catalogue and reads nothing", func(t *testing.T) {
		res := r.mustCall(t, "get_protections", `{}`)
		if !strings.Contains(res.Content, "kaddie.org API group") || !strings.Contains(res.Content, "kaddie-agent-read") {
			t.Errorf("content:\n%s", res.Content)
		}
		if res.ClusterWide || len(res.Namespaces) != 0 || len(res.Objects) != 0 {
			t.Errorf("attribution = %+v", res.Attribution)
		}
	})

	t.Run("the catalog lists the built-ins in base 10.2 order", func(t *testing.T) {
		var got []string
		for _, d := range r.catalog.Tools {
			got = append(got, d.WireName)
		}
		want := []string{"list_api_resources", "describe_type", "list_resources", "get_resource", "get_events", "get_pod_logs", "get_topology", "get_metrics", "get_protections"}
		if len(got) < len(want) || strings.Join(got[:len(want)], ",") != strings.Join(want, ",") {
			t.Errorf("catalog = %v, want it to start with %v", got, want)
		}
	})
}

func ptrTo[T any](v T) *T { return &v }
