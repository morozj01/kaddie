package events_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/morozj01/kaddie/pkg/redact"
	"github.com/morozj01/kaddie/pkg/tools/kube/events"
	"github.com/morozj01/kaddie/pkg/tools/kube/internal/kubetest"
)

var (
	podT  = kubetest.Readable("", "v1", "pods", "Pod", true)
	nodeT = kubetest.Readable("", "v1", "nodes", "Node", false)
	depT  = kubetest.Readable("apps", "v1", "deployments", "Deployment", true)
	evT   = kubetest.Readable("", "v1", "events", "Event", true)
	t0    = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
)

type call struct {
	namespace string
	opts      metav1.ListOptions
}

// lister returns pages of events, one per call, and records every call.
type lister struct {
	pages [][]corev1.Event
	err   error
	calls []call
}

func (l *lister) List(_ context.Context, ns string, opts metav1.ListOptions) (*corev1.EventList, error) {
	l.calls = append(l.calls, call{ns, opts})
	if l.err != nil {
		return nil, l.err
	}
	i := len(l.calls) - 1
	out := &corev1.EventList{Items: l.pages[i]}
	if i+1 < len(l.pages) {
		out.Continue = fmt.Sprintf("page-%d", i+1)
	}
	return out, nil
}

func event(n int, apiVersion, kind, name string) corev1.Event {
	return corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: fmt.Sprintf("ev-%04d", n), Namespace: "shop"},
		InvolvedObject: corev1.ObjectReference{APIVersion: apiVersion, Kind: kind, Name: name, Namespace: "shop"},
		Type:           "Warning", Reason: "BackOff", Message: fmt.Sprintf("message %d", n),
		FirstTimestamp: metav1.NewTime(t0.Add(time.Duration(n) * time.Second)),
		LastTimestamp:  metav1.NewTime(t0.Add(time.Duration(n) * time.Second)),
		Count:          int32(n),
		Source:         corev1.EventSource{Component: "kubelet"},
	}
}

func newDeps(l *lister, ty *kubetest.Types, red events.TextRedactor) events.Deps {
	return events.Deps{Events: l, Types: ty, Redactor: red}
}

func run(t *testing.T, d events.Deps, args string) (events.Result, string, error) {
	t.Helper()
	res, err := kubetest.Run(events.Tools(d), "get_events", args)
	if err != nil {
		return events.Result{}, "", err
	}
	var out events.Result
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatalf("%v\n%s", err, res.Content)
	}
	return out, res.Content, nil
}

func allTypes() *kubetest.Types { return kubetest.NewTypes(podT, nodeT, depT, evT) }

func TestGetEvents_AsksTheAPIServerForOneObject(t *testing.T) {
	l := &lister{pages: [][]corev1.Event{{event(1, "v1", "Pod", "web-1")}}}
	out, content, err := run(t, newDeps(l, allTypes(), kubetest.Redactor(t)), `{"kind":"pods","namespace":"shop","name":"web-1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.calls) != 1 || l.calls[0].namespace != "shop" {
		t.Fatalf("calls = %+v", l.calls)
	}
	want := "involvedObject.kind=Pod,involvedObject.name=web-1,involvedObject.namespace=shop"
	if got := l.calls[0].opts.FieldSelector; got != want {
		t.Errorf("field selector = %q, want %q", got, want)
	}
	if len(out.Events) != 1 || out.Events[0].Reason != "BackOff" || out.Events[0].Component != "kubelet" || out.Events[0].Count != 1 {
		t.Errorf("events = %+v", out.Events)
	}
	if strings.Contains(content, "&#") {
		t.Errorf("HTML escapes in %s", content)
	}
}

// Events about a cluster-scoped object can live in any namespace; the read
// is attributed to the namespaces of the events it returns.
func TestGetEvents_ClusterScopedKindListsAcrossNamespaces(t *testing.T) {
	inKubeSystem := event(2, "v1", "Node", "node-a")
	inKubeSystem.Namespace = "kube-system"
	inDefault := event(3, "v1", "Node", "node-a")
	inDefault.Namespace = "default"
	l := &lister{pages: [][]corev1.Event{{event(1, "v1", "Node", "node-a"), inKubeSystem, inDefault}}}
	res, err := kubetest.Run(events.Tools(newDeps(l, allTypes(), kubetest.Redactor(t))), "get_events", `{"kind":"Node","name":"node-a"}`)
	if err != nil {
		t.Fatal(err)
	}
	if l.calls[0].namespace != "" || strings.Contains(l.calls[0].opts.FieldSelector, "involvedObject.namespace") {
		t.Errorf("call = %+v", l.calls[0])
	}
	if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[default kube-system shop]" ||
		len(res.Objects) != 1 || res.Objects[0].Kind != "Node" || res.Objects[0].Namespace != "" {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

func TestGetEvents_ClusterScopedKindWithNoEventsHasNoNamespace(t *testing.T) {
	l := &lister{pages: [][]corev1.Event{{}}}
	res, err := kubetest.Run(events.Tools(newDeps(l, allTypes(), kubetest.Redactor(t))), "get_events", `{"kind":"Node","name":"node-a"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.ClusterWide || len(res.Namespaces) != 0 {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

func TestGetEvents_NamespaceRules(t *testing.T) {
	for name, args := range map[string]string{
		"a namespaced kind needs a namespace":       `{"kind":"Pod","name":"x"}`,
		"a cluster-scoped kind refuses a namespace": `{"kind":"Node","namespace":"shop","name":"x"}`,
	} {
		l := &lister{}
		if _, _, err := run(t, newDeps(l, allTypes(), kubetest.Redactor(t)), args); kubetest.Reason(err) != "InvalidArguments" {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(l.calls) != 0 {
			t.Errorf("%s: the API server was called", name)
		}
	}
}

func TestGetEvents_AttributionNamesTheNamespaceAndTheObject(t *testing.T) {
	l := &lister{pages: [][]corev1.Event{{}}}
	res, err := kubetest.Run(events.Tools(newDeps(l, allTypes(), kubetest.Redactor(t))), "get_events", `{"kind":"deployments","namespace":"shop","name":"web"}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[shop]" || len(res.Objects) != 1 {
		t.Fatalf("attribution = %+v", res.Attribution)
	}
	if o := res.Objects[0]; o.APIGroup != "apps" || o.Kind != "Deployment" || o.Namespace != "shop" || o.Name != "web" {
		t.Errorf("object = %+v", o)
	}
}

func TestGetEvents_KeepsTheNewest100OldestFirst(t *testing.T) {
	var evs []corev1.Event
	for i := 150; i >= 1; i-- { // the API server's order is arbitrary
		evs = append(evs, event(i, "v1", "Pod", "web-1"))
	}
	out, _, err := run(t, newDeps(&lister{pages: [][]corev1.Event{evs}}, allTypes(), kubetest.Redactor(t)), `{"kind":"Pod","namespace":"shop","name":"web-1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Events) != events.MaxEvents || out.Omitted != 50 {
		t.Fatalf("%d events, %d omitted", len(out.Events), out.Omitted)
	}
	if out.Events[0].Message != "message 51" || out.Events[99].Message != "message 150" {
		t.Errorf("window = %q .. %q", out.Events[0].Message, out.Events[99].Message)
	}
}

func TestGetEvents_PagesAreScannedUpToACap(t *testing.T) {
	page := func(from int) []corev1.Event {
		var evs []corev1.Event
		for i := 0; i < 500; i++ {
			evs = append(evs, event(from+i, "v1", "Pod", "web-1"))
		}
		return evs
	}
	t.Run("a short object is read to the end", func(t *testing.T) {
		l := &lister{pages: [][]corev1.Event{page(0), page(500)}}
		out, _, err := run(t, newDeps(l, allTypes(), kubetest.Redactor(t)), `{"kind":"Pod","namespace":"shop","name":"web-1"}`)
		if err != nil || out.Partial || len(l.calls) != 2 || l.calls[1].opts.Continue != "page-1" {
			t.Errorf("partial %v, %d calls, err %v", out.Partial, len(l.calls), err)
		}
		if out.Events[99].Message != "message 999" {
			t.Errorf("the newest event is %q", out.Events[99].Message)
		}
	})
	t.Run("a busy object stops at 2000 and says so", func(t *testing.T) {
		l := &lister{pages: [][]corev1.Event{page(0), page(500), page(1000), page(1500), page(2000)}}
		out, _, err := run(t, newDeps(l, allTypes(), kubetest.Redactor(t)), `{"kind":"Pod","namespace":"shop","name":"web-1"}`)
		if err != nil || !out.Partial || len(l.calls) != 4 {
			t.Errorf("partial %v, %d calls, err %v", out.Partial, len(l.calls), err)
		}
	})
}

func TestGetEvents_AnotherGroupsKindOfTheSameNameIsDropped(t *testing.T) {
	l := &lister{pages: [][]corev1.Event{{
		event(1, "apps/v1", "Deployment", "web"),
		event(2, "extensions/v1beta1", "Deployment", "web"),
	}}}
	out, _, err := run(t, newDeps(l, allTypes(), kubetest.Redactor(t)), `{"kind":"Deployment","namespace":"shop","name":"web"}`)
	if err != nil || len(out.Events) != 1 || out.Events[0].Message != "message 1" {
		t.Errorf("events = %+v, err %v", out.Events, err)
	}
}

func TestGetEvents_FallsBackToTheTimeTheWriterSet(t *testing.T) {
	old := event(1, "v1", "Pod", "web-1")
	old.LastTimestamp, old.FirstTimestamp = metav1.Time{}, metav1.Time{}
	old.EventTime = metav1.NewMicroTime(t0)
	series := event(2, "v1", "Pod", "web-1")
	series.LastTimestamp, series.FirstTimestamp = metav1.Time{}, metav1.Time{}
	series.EventTime = metav1.NewMicroTime(t0.Add(-time.Hour))
	series.Series = &corev1.EventSeries{Count: 7, LastObservedTime: metav1.NewMicroTime(t0.Add(time.Minute))}
	out, _, err := run(t, newDeps(&lister{pages: [][]corev1.Event{{series, old}}}, allTypes(), kubetest.Redactor(t)), `{"kind":"Pod","namespace":"shop","name":"web-1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out.Events[0].Message != "message 1" || out.Events[1].Message != "message 2" || out.Events[1].Count != 7 {
		t.Errorf("events = %+v", out.Events)
	}
	if !out.Events[1].LastTimestamp.Equal(t0.Add(time.Minute)) {
		t.Errorf("last = %v", out.Events[1].LastTimestamp)
	}
}

// T32 (events): every free-text field of an event is a place a secret can be
// planted, and none survives.
func TestT32_PlantedSecretsInEventsNeverLeave(t *testing.T) {
	ev := event(1, "v1", "Pod", "web-1")
	ev.Message = kubetest.PlantedText()
	ev.Reason = "Failed" + kubetest.Token
	ev.Source.Component = "kubelet " + kubetest.Token
	ev.InvolvedObject.FieldPath = "spec.containers{" + kubetest.Token + "}"
	ev.Type = "Warning " + kubetest.Token
	_, content, err := run(t, newDeps(&lister{pages: [][]corev1.Event{{ev}}}, allTypes(), kubetest.Redactor(t)), `{"kind":"Pod","namespace":"shop","name":"web-1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if leaks := kubetest.Leaks(content); len(leaks) > 0 {
		t.Errorf("planted secrets in the result: %q\n%s", leaks, content)
	}
	if !strings.Contains(content, "<redacted:") || !strings.Contains(content, "connecting to postgres://app:<redacted:uri-password:") {
		t.Errorf("the redaction left no tags, or ate the rest of the line:\n%s", content)
	}
}

func TestGetEvents_RedactionFailureDropsTheResult(t *testing.T) {
	failing := failer{}
	res, err := kubetest.Run(events.Tools(newDeps(&lister{pages: [][]corev1.Event{{event(1, "v1", "Pod", "web-1")}}}, allTypes(), failing)), "get_events", `{"kind":"Pod","namespace":"shop","name":"web-1"}`)
	if err == nil || !isRedactionFailure(err) {
		t.Fatalf("err = %v, want redaction failure", err)
	}
	if res.Content != "" {
		t.Errorf("content %q returned with a failed redaction", res.Content)
	}
}

type failer struct{}

func (failer) RedactText(context.Context, string) (string, error) {
	return "", redact.ErrRedactionFailed
}

func isRedactionFailure(err error) bool {
	return strings.Contains(err.Error(), redact.ErrRedactionFailed.Error())
}

func TestGetEvents_ForbiddenReads(t *testing.T) {
	t.Run("a kind that isn't readable is refused without an API call", func(t *testing.T) {
		ty := allTypes()
		ty.SetStatus("apps", "Deployment", "type-only")
		l := &lister{}
		if _, _, err := run(t, newDeps(l, ty, kubetest.Redactor(t)), `{"kind":"Deployment","namespace":"shop","name":"web"}`); kubetest.Reason(err) != "Forbidden" {
			t.Errorf("err = %v", err)
		}
		if len(l.calls) != 0 {
			t.Error("the API server was called")
		}
	})
	t.Run("events that aren't readable are refused without an API call", func(t *testing.T) {
		ty := allTypes()
		ty.SetStatus("", "Event", "type-only")
		l := &lister{}
		if _, _, err := run(t, newDeps(l, ty, kubetest.Redactor(t)), `{"kind":"Pod","namespace":"shop","name":"web-1"}`); kubetest.Reason(err) != "Forbidden" {
			t.Errorf("err = %v", err)
		}
		if len(l.calls) != 0 {
			t.Error("the API server was called")
		}
	})
	t.Run("a 403 from the API server is Forbidden and flips events to type-only", func(t *testing.T) {
		ty := allTypes()
		l := &lister{err: kubetest.Forbidden("", "events")}
		if _, _, err := run(t, newDeps(l, ty, kubetest.Redactor(t)), `{"kind":"Pod","namespace":"shop","name":"web-1"}`); kubetest.Reason(err) != "Forbidden" {
			t.Errorf("err = %v", err)
		}
		if len(ty.DeniedTypes) != 1 || ty.DeniedTypes[0].Resource != "events" {
			t.Errorf("denied = %+v", ty.DeniedTypes)
		}
	})
}

func TestGetEvents_SchemaBoundsTheArguments(t *testing.T) {
	d := newDeps(&lister{}, allTypes(), kubetest.Redactor(t))
	for name, args := range map[string]string{
		"no name":             `{"kind":"Pod","namespace":"shop"}`,
		"a name with a comma": `{"kind":"Pod","namespace":"shop","name":"a,involvedObject.kind=Secret"}`,
		"an uppercase space":  `{"kind":"Pod","namespace":"Shop","name":"x"}`,
		"an unknown argument": `{"kind":"Pod","namespace":"shop","name":"x","limit":500}`,
	} {
		if _, err := kubetest.Run(events.Tools(d), "get_events", args); kubetest.Reason(err) != "InvalidArguments" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
