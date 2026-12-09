// Package events serves get_events (base §10.2): the Events about one object,
// at most 100, newest kept, with every free-text field redacted by the
// signatures of base §10.3 before it leaves. The kind of the object and the
// events type must both be readable, since an event message is cluster data
// about the object.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/kubernetes"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/tools/api"
	"github.com/morozj01/kaddie/pkg/tools/attribution"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
	"github.com/morozj01/kaddie/pkg/tools/kube/discovery"
	"github.com/morozj01/kaddie/pkg/tools/kube/readable"
)

const (
	// MaxEvents is get_events' ceiling (base §10.2).
	MaxEvents = 100

	pageSize   = 500
	maxScanned = 2000

	description = "Return the Events about one object, redacted: at most 100, the newest, oldest first, " +
		"each with type, reason, message, count, first and last timestamp, component and fieldPath. " +
		"`kind` is a Kind or a plural resource name, in any case; pass `group` when the name exists in several groups. " +
		"The kind and events must be `readable`. `namespace` is required for a namespaced kind and must be omitted for a cluster-scoped one."

	nsPattern   = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	namePattern = `^[A-Za-z0-9][-A-Za-z0-9_.:]*$`
)

// Lister lists Events with a field selector, in one namespace or, with an
// empty namespace, in all.
type Lister interface {
	List(ctx context.Context, namespace string, opts metav1.ListOptions) (*corev1.EventList, error)
}

// KubeLister reads core/v1 Events, which also serve those written through
// events.k8s.io.
type KubeLister struct{ Client kubernetes.Interface }

func (k KubeLister) List(ctx context.Context, namespace string, opts metav1.ListOptions) (*corev1.EventList, error) {
	return k.Client.CoreV1().Events(namespace).List(ctx, opts)
}

type TextRedactor interface {
	RedactText(ctx context.Context, text string) (string, error)
}

type Deps struct {
	Events   Lister
	Types    readable.Types
	Redactor TextRedactor
}

func Tools(d Deps) []catalog.Builtin {
	return []catalog.Builtin{{
		Def: api.ToolDef{
			WireName:    "get_events",
			Description: description,
			InputSchema: json.RawMessage(`{"type":"object","properties":{` +
				`"kind":{"type":"string","minLength":1,"maxLength":253,"description":"Kind or plural resource name, any case."},` +
				`"group":{"type":"string","maxLength":253,"description":"API group; empty for the core group. Omit to search every group."},` +
				`"namespace":{"type":"string","maxLength":63,"pattern":"` + nsPattern + `"},` +
				`"name":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + namePattern + `"}},` +
				`"required":["kind","name"]}`),
		},
		Handle: d.get,
	}}
}

type args struct {
	Kind      string  `json:"kind"`
	Group     *string `json:"group"`
	Namespace string  `json:"namespace"`
	Name      string  `json:"name"`
}

type Event struct {
	Type           string    `json:"type,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	Message        string    `json:"message,omitempty"`
	Count          int32     `json:"count,omitempty"`
	FirstTimestamp time.Time `json:"firstTimestamp"`
	LastTimestamp  time.Time `json:"lastTimestamp"`
	Component      string    `json:"component,omitempty"`
	FieldPath      string    `json:"fieldPath,omitempty"`
}

// Result is get_events' content. Omitted counts the older events left out;
// Partial says more events exist than were scanned.
type Result struct {
	Events  []Event `json:"events"`
	Omitted int     `json:"omitted"`
	Partial bool    `json:"partial,omitempty"`
}

func (d Deps) get(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a args
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	kind, err := d.Types.ResolveReadable(ctx, a.Kind, a.Group)
	if err != nil {
		return catalog.Result{}, err
	}
	evType, err := d.Types.ResolveReadable(ctx, "events", readable.Core())
	if err != nil {
		return catalog.Result{}, err
	}
	switch {
	case kind.Namespaced && a.Namespace == "":
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, fmt.Sprintf("%s is namespaced: pass namespace", kind.Ref()))
	case !kind.Namespaced && a.Namespace != "":
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, fmt.Sprintf("%s is cluster-scoped: omit namespace", kind.Ref()))
	}

	sel := []fields.Selector{
		fields.OneTermEqualSelector("involvedObject.kind", kind.Kind),
		fields.OneTermEqualSelector("involvedObject.name", a.Name),
	}
	if kind.Namespaced {
		sel = append(sel, fields.OneTermEqualSelector("involvedObject.namespace", a.Namespace))
	}
	found, partial, err := d.scan(ctx, evType, kind, a.Namespace, fields.AndSelectors(sel...).String())
	if err != nil {
		return catalog.Result{}, err
	}

	sort.SliceStable(found, func(i, j int) bool { return lastSeen(found[i]).Before(lastSeen(found[j])) })
	omitted := 0
	if len(found) > MaxEvents {
		omitted = len(found) - MaxEvents
		found = found[omitted:]
	}
	out := Result{Events: make([]Event, 0, len(found)), Omitted: omitted, Partial: partial}
	for i := range found {
		ev, err := d.shape(ctx, &found[i])
		if err != nil {
			return catalog.Result{}, err
		}
		out.Events = append(out.Events, ev)
	}
	content, err := catalog.JSON(out)
	if err != nil {
		return catalog.Result{}, err
	}
	ref := session.ObjectRef{APIGroup: kind.Group, Kind: kind.Kind, Namespace: a.Namespace, Name: a.Name}
	return catalog.Result{ContentType: "application/json", Content: content, Attribution: attribute(ref, kind.Namespaced, found)}, nil
}

// attribute names the object and the namespaces of the events returned. The
// events about a cluster-scoped object can be in any namespace, and each
// says something about that namespace.
func attribute(ref session.ObjectRef, namespaced bool, returned []corev1.Event) api.Attribution {
	obj := attribution.Object(ref, namespaced)
	ns := obj.Namespaces
	for i := range returned {
		if returned[i].Namespace != "" {
			ns = append(ns, returned[i].Namespace)
		}
	}
	return attribution.New(ns, obj.ClusterWide, obj.Objects)
}

// scan pages through the matching events. Field selectors can't narrow by API
// group, so events about another group's kind of the same name are dropped
// here.
func (d Deps) scan(ctx context.Context, evType, kind discovery.Type, namespace, selector string) (found []corev1.Event, partial bool, err error) {
	opts := metav1.ListOptions{FieldSelector: selector, Limit: pageSize}
	scanned := 0
	for {
		list, err := d.Events.List(ctx, namespace, opts)
		if err != nil {
			return nil, false, readable.KubeError(err, func() { d.Types.Denied(evType) })
		}
		scanned += len(list.Items)
		for _, ev := range list.Items {
			if groupOf(ev.InvolvedObject.APIVersion) == kind.Group {
				found = append(found, ev)
			}
		}
		if list.Continue == "" {
			return found, false, nil
		}
		if scanned >= maxScanned {
			return found, true, nil
		}
		opts.Continue = list.Continue
	}
}

func groupOf(apiVersion string) string {
	group, _, found := strings.Cut(apiVersion, "/")
	if !found {
		return ""
	}
	return group
}

// lastSeen is when the event last happened, from whichever field the writer
// set: events.k8s.io writers use eventTime and series, core writers use
// lastTimestamp.
func lastSeen(ev corev1.Event) time.Time {
	switch {
	case ev.Series != nil && !ev.Series.LastObservedTime.IsZero():
		return ev.Series.LastObservedTime.Time
	case !ev.LastTimestamp.IsZero():
		return ev.LastTimestamp.Time
	case !ev.EventTime.IsZero():
		return ev.EventTime.Time
	case !ev.FirstTimestamp.IsZero():
		return ev.FirstTimestamp.Time
	}
	return ev.CreationTimestamp.Time
}

func firstSeen(ev corev1.Event) time.Time {
	switch {
	case !ev.FirstTimestamp.IsZero():
		return ev.FirstTimestamp.Time
	case !ev.EventTime.IsZero():
		return ev.EventTime.Time
	}
	return ev.CreationTimestamp.Time
}

func (d Deps) shape(ctx context.Context, ev *corev1.Event) (Event, error) {
	component := ev.Source.Component
	if component == "" {
		component = ev.ReportingController
	}
	out := Event{
		Count:          eventCount(ev),
		FirstTimestamp: firstSeen(*ev).UTC(), LastTimestamp: lastSeen(*ev).UTC(),
	}
	for _, f := range []struct {
		to   *string
		from string
	}{
		{&out.Type, ev.Type}, {&out.Reason, ev.Reason}, {&out.Message, ev.Message}, {&out.Component, component}, {&out.FieldPath, ev.InvolvedObject.FieldPath},
	} {
		if f.from == "" {
			continue
		}
		text, err := d.Redactor.RedactText(ctx, f.from)
		if err != nil {
			return Event{}, err
		}
		*f.to = text
	}
	return out, nil
}

func eventCount(ev *corev1.Event) int32 {
	if ev.Series != nil && ev.Series.Count > 0 {
		return ev.Series.Count
	}
	return ev.Count
}
