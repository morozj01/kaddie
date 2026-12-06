// Package topology serves get_topology (base §10.2): for one namespace, the
// owner graph of its workloads and, for each Service, its EndpointSlices and
// the Pods they point at. The graph is built by code from live lists of a
// fixed set of kinds, each of which must be readable; a kind that isn't, or that the cluster lacks, is
// named in the result instead of failing it. Only names, kinds and a short
// state per object are returned, never a spec, and the whole result is
// redacted (base §10.3) before it leaves.
package topology

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/morozj01/kaddie/pkg/tools/api"
	"github.com/morozj01/kaddie/pkg/tools/attribution"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
	"github.com/morozj01/kaddie/pkg/tools/kube/readable"
)

const (
	// perKind bounds one list; more objects than this make the graph partial.
	perKind = 500

	serviceLabel = "kubernetes.io/service-name"

	description = "Return the topology of one namespace, built by code: the owner tree of its workloads " +
		"(Deployment, ReplicaSet, StatefulSet, DaemonSet, CronJob, Job, Pod) with a short state for each, and for each Service " +
		"its EndpointSlices and the Pods they point at, with their readiness. Kinds that aren't readable or don't exist are listed " +
		"in `unreadable` and left out. Use get_resource for an object's full spec."

	nsPattern = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
)

// kinds are the objects the graph is built from. Order is the order of roots
// in the result.
var kinds = []struct{ group, kind string }{
	{"apps", "Deployment"}, {"apps", "StatefulSet"}, {"apps", "DaemonSet"}, {"batch", "CronJob"}, {"batch", "Job"},
	{"apps", "ReplicaSet"}, {"", "Pod"}, {"", "Service"}, {"discovery.k8s.io", "EndpointSlice"},
}

// TextRedactor is pkg/redact's RedactText.
type TextRedactor interface {
	RedactText(ctx context.Context, text string) (string, error)
}

// Deps are what get_topology needs.
type Deps struct {
	Dynamic  dynamic.Interface
	Types    readable.Types
	Redactor TextRedactor
}

// Tools returns get_topology.
func Tools(d Deps) []catalog.Builtin {
	return []catalog.Builtin{{
		Def: api.ToolDef{
			WireName:    "get_topology",
			Description: description,
			InputSchema: json.RawMessage(`{"type":"object","properties":{` +
				`"namespace":{"type":"string","minLength":1,"maxLength":63,"pattern":"` + nsPattern + `"}},` +
				`"required":["namespace"]}`),
		},
		Handle: d.get,
	}}
}

// Ref names an object.
type Ref struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Node is one object of the owner tree. OwnedBy is set on a root whose owner
// isn't in the tree.
type Node struct {
	Kind     string  `json:"kind"`
	Name     string  `json:"name"`
	State    string  `json:"state,omitempty"`
	OwnedBy  *Ref    `json:"ownedBy,omitempty"`
	Children []*Node `json:"children,omitempty"`
}

// Service is a Service with its EndpointSlices.
type Service struct {
	Name           string  `json:"name"`
	Type           string  `json:"type,omitempty"`
	EndpointSlices []Slice `json:"endpointSlices"`
}

// Slice is an EndpointSlice and the Pods its endpoints target.
type Slice struct {
	Name string `json:"name"`
	// OtherEndpoints counts endpoints that don't target a Pod.
	OtherEndpoints int           `json:"otherEndpoints,omitempty"`
	Pods           []SlicePodRef `json:"pods"`
}

// SlicePodRef is a Pod an endpoint targets and whether the endpoint is ready.
type SlicePodRef struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

// Result is get_topology's content.
type Result struct {
	Namespace  string    `json:"namespace"`
	Roots      []*Node   `json:"roots"`
	Services   []Service `json:"services"`
	Unreadable []string  `json:"unreadable,omitempty"`
	Partial    []string  `json:"partial,omitempty"`
}

func (d Deps) get(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a struct {
		Namespace string `json:"namespace"`
	}
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	lists := map[string][]unstructured.Unstructured{}
	out := Result{Namespace: a.Namespace}
	for _, k := range kinds {
		t, err := d.Types.ResolveReadable(ctx, k.kind, readable.Group(k.group))
		if err != nil {
			if notServed(err) {
				out.Unreadable = append(out.Unreadable, strings.TrimSpace(k.group+" "+k.kind))
				continue
			}
			return catalog.Result{}, err
		}
		list, err := d.Dynamic.Resource(t.GVR()).Namespace(a.Namespace).List(ctx, metav1.ListOptions{Limit: perKind})
		if err != nil {
			return catalog.Result{}, readable.KubeError(err, func() { d.Types.Denied(t) })
		}
		lists[k.kind] = list.Items
		if list.GetContinue() != "" {
			out.Partial = append(out.Partial, fmt.Sprintf("%s: more than %d exist", k.kind, perKind))
		}
	}
	if len(out.Unreadable) == len(kinds) {
		return catalog.Result{}, api.NewError(api.ReasonForbidden, "none of the kinds the topology is built from is readable")
	}
	out.Roots, out.Services = build(lists)

	b, err := catalog.JSON(out)
	if err != nil {
		return catalog.Result{}, err
	}
	content, err := d.Redactor.RedactText(ctx, b)
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{ContentType: "application/json", Content: content, Attribution: attribution.List(true, a.Namespace)}, nil
}

// notServed is a kind the cluster doesn't have or the agent can't read.
func notServed(err error) bool {
	var ae *api.Error
	return errors.As(err, &ae) && (ae.Reason == api.ReasonForbidden || ae.Reason == api.ReasonInvalidArguments)
}
