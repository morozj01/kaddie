// Package metrics serves get_metrics (base §10.2): the usage the metrics-server
// reports through metrics.k8s.io, for one Pod or Node or a list of them. The
// types must be readable like any other, so a cluster without a
// metrics-server, or a read role without metrics.k8s.io, answers with an
// error that says which.
package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/morozj01/kaddie/pkg/tools/api"
	"github.com/morozj01/kaddie/pkg/tools/attribution"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
	"github.com/morozj01/kaddie/pkg/tools/kube/readable"
)

const (
	// MaxItems bounds a list of metrics. The metrics API doesn't paginate, so
	// the bound is applied to what it returns, by name.
	MaxItems = 100

	group = "metrics.k8s.io"

	description = "Return resource usage from the metrics-server (metrics.k8s.io), redacted. `kind` is Pod or Node. " +
		"For a Pod, pass `namespace` and optionally `name`; without `namespace` every pod in the cluster is listed. " +
		"For a Node, omit `namespace`; pass `name` for one node. A list holds at most 100 items, by name, and says how many it left out. " +
		"Values are the current usage (cpu in cores or millicores, memory in bytes or Mi), not limits or history; " +
		"use the Prometheus tools for history."

	nsPattern   = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	namePattern = `^[A-Za-z0-9][-A-Za-z0-9_.:]*$`
)

// Redactor is pkg/redact's RedactObject.
type Redactor interface {
	RedactObject(ctx context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error)
}

// Deps are what get_metrics needs.
type Deps struct {
	Dynamic  dynamic.Interface
	Types    readable.Types
	Redactor Redactor
}

// Tools returns get_metrics.
func Tools(d Deps) []catalog.Builtin {
	return []catalog.Builtin{{
		Def: api.ToolDef{
			WireName:    "get_metrics",
			Description: description,
			InputSchema: json.RawMessage(`{"type":"object","properties":{` +
				`"kind":{"type":"string","minLength":1,"maxLength":64,"description":"Pod or Node."},` +
				`"namespace":{"type":"string","maxLength":63,"pattern":"` + nsPattern + `"},` +
				`"name":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + namePattern + `"}},` +
				`"required":["kind"]}`),
		},
		Handle: d.get,
	}}
}

type args struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func (d Deps) get(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a args
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	var resource string
	switch strings.ToLower(a.Kind) {
	case "pod", "pods", "podmetrics":
		resource = "pods"
	case "node", "nodes", "nodemetrics":
		resource = "nodes"
	default:
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "kind must be Pod or Node")
	}
	namespaced := resource == "pods"
	switch {
	case !namespaced && a.Namespace != "":
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "nodes are cluster-scoped: omit namespace")
	case namespaced && a.Namespace == "" && a.Name != "":
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "a pod's metrics need its namespace")
	}
	t, err := d.Types.ResolveReadable(ctx, resource, readable.Group(group))
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) && ae.Reason == api.ReasonInvalidArguments {
			return catalog.Result{}, api.NewError(api.ReasonSourceUnavailable, group+" is not served by this cluster: no metrics-server is installed")
		}
		return catalog.Result{}, err
	}
	var ri dynamic.ResourceInterface = d.Dynamic.Resource(t.GVR())
	if namespaced && a.Namespace != "" {
		ri = d.Dynamic.Resource(t.GVR()).Namespace(a.Namespace)
	}
	onDenied := func() { d.Types.Denied(t) }
	apiVersion := group + "/" + t.Version

	var body map[string]any
	if a.Name != "" {
		obj, err := ri.Get(ctx, a.Name, metav1.GetOptions{})
		if err != nil {
			return catalog.Result{}, readable.KubeError(err, onDenied)
		}
		body, err = d.Redactor.RedactObject(ctx, t.GVK(), summarize(apiVersion, t.Kind, obj.Object))
		if err != nil {
			return catalog.Result{}, err
		}
	} else {
		list, err := ri.List(ctx, metav1.ListOptions{})
		if err != nil {
			return catalog.Result{}, readable.KubeError(err, onDenied)
		}
		slices.SortFunc(list.Items, func(x, y unstructured.Unstructured) int {
			return strings.Compare(x.GetNamespace()+"/"+x.GetName(), y.GetNamespace()+"/"+y.GetName())
		})
		omitted := 0
		if len(list.Items) > MaxItems {
			omitted = len(list.Items) - MaxItems
			list.Items = list.Items[:MaxItems]
		}
		items := make([]map[string]any, 0, len(list.Items))
		for i := range list.Items {
			item, err := d.Redactor.RedactObject(ctx, t.GVK(), summarize(apiVersion, t.Kind, list.Items[i].Object))
			if err != nil {
				return catalog.Result{}, err
			}
			items = append(items, item)
		}
		body = map[string]any{"apiVersion": apiVersion, "kind": t.Kind + "List", "items": items, "omitted": omitted}
	}
	content, err := catalog.JSON(body)
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{ContentType: "application/json", Content: content, Attribution: attribution.List(namespaced, a.Namespace)}, nil
}

// summarize keeps the identity and the usage of a PodMetrics or NodeMetrics:
// the labels the metrics-server copies from the pod are left out.
func summarize(apiVersion, kind string, obj map[string]any) map[string]any {
	out := map[string]any{"apiVersion": apiVersion, "kind": kind}
	if md, ok := obj["metadata"].(map[string]any); ok {
		kept := map[string]any{}
		for _, k := range []string{"name", "namespace", "creationTimestamp"} {
			if v, ok := md[k]; ok {
				kept[k] = v
			}
		}
		out["metadata"] = kept
	}
	for _, k := range []string{"timestamp", "window", "containers", "usage"} {
		if v, ok := obj[k]; ok {
			out[k] = v
		}
	}
	return out
}
