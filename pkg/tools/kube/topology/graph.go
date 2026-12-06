package topology

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// build is the whole graph, from the objects each kind's list returned. It is
// pure: the same lists give the same result.
func build(lists map[string][]unstructured.Unstructured) ([]*Node, []Service) {
	order := map[string]int{}
	for i, k := range kinds {
		order[k.kind] = i
	}
	byRef := map[Ref]*Node{}
	var all []*Node
	owners := map[*Node][]Ref{}
	for _, k := range kinds {
		switch k.kind {
		case "Service", "EndpointSlice":
			continue
		}
		for i := range lists[k.kind] {
			obj := &lists[k.kind][i]
			n := &Node{Kind: k.kind, Name: obj.GetName(), State: state(k.kind, obj.Object)}
			byRef[Ref{n.Kind, n.Name}] = n
			all = append(all, n)
			owners[n] = ownerRefs(obj)
		}
	}
	sortNodes(all, order)

	parent := map[*Node]*Node{}
	roots := []*Node{}
	for _, n := range all {
		var p *Node
		for _, o := range owners[n] {
			if cand, ok := byRef[o]; ok && !descendsFrom(cand, n, parent) {
				p = cand
				break
			}
		}
		switch {
		case p != nil:
			parent[n] = p
			p.Children = append(p.Children, n)
		default:
			if len(owners[n]) > 0 {
				first := owners[n][0]
				n.OwnedBy = &first
			}
			roots = append(roots, n)
		}
	}
	return roots, services(lists["Service"], lists["EndpointSlice"])
}

// descendsFrom is true when n is cand or one of cand's ancestors, so making
// cand n's parent would close a loop. Owner references are written by
// whoever may create an object, so a loop can exist.
func descendsFrom(cand, n *Node, parent map[*Node]*Node) bool {
	for x := cand; x != nil; x = parent[x] {
		if x == n {
			return true
		}
	}
	return false
}

func sortNodes(ns []*Node, order map[string]int) {
	slices.SortFunc(ns, func(a, b *Node) int {
		return cmp.Or(cmp.Compare(order[a.Kind], order[b.Kind]), strings.Compare(a.Name, b.Name))
	})
}

// ownerRefs lists the owners of obj by kind and name, the controller first.
func ownerRefs(obj *unstructured.Unstructured) []Ref {
	var ctrl, rest []Ref
	for _, o := range obj.GetOwnerReferences() {
		r := Ref{o.Kind, o.Name}
		if o.Controller != nil && *o.Controller {
			ctrl = append(ctrl, r)
		} else {
			rest = append(rest, r)
		}
	}
	return append(ctrl, rest...)
}

func services(svcs, endpointSlices []unstructured.Unstructured) []Service {
	bySvc := map[string][]Slice{}
	for i := range endpointSlices {
		sl := &endpointSlices[i]
		name := sl.GetLabels()[serviceLabel]
		if name == "" {
			continue
		}
		bySvc[name] = append(bySvc[name], slice(sl))
	}
	out := make([]Service, 0, len(svcs))
	for i := range svcs {
		svc := &svcs[i]
		typ, _, _ := unstructured.NestedString(svc.Object, "spec", "type")
		sl := bySvc[svc.GetName()]
		if sl == nil {
			sl = []Slice{}
		}
		slices.SortFunc(sl, func(a, b Slice) int { return strings.Compare(a.Name, b.Name) })
		out = append(out, Service{Name: svc.GetName(), Type: typ, EndpointSlices: sl})
	}
	slices.SortFunc(out, func(a, b Service) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func slice(sl *unstructured.Unstructured) Slice {
	out := Slice{Name: sl.GetName(), Pods: []SlicePodRef{}}
	eps, _, _ := unstructured.NestedSlice(sl.Object, "endpoints")
	for _, e := range eps {
		ep, _ := e.(map[string]any)
		kind, _, _ := unstructured.NestedString(ep, "targetRef", "kind")
		name, _, _ := unstructured.NestedString(ep, "targetRef", "name")
		if kind != "Pod" || name == "" {
			out.OtherEndpoints++
			continue
		}
		// A nil ready condition means ready (discovery.k8s.io/v1).
		ready, found, _ := unstructured.NestedBool(ep, "conditions", "ready")
		out.Pods = append(out.Pods, SlicePodRef{Name: name, Ready: !found || ready})
	}
	slices.SortFunc(out.Pods, func(a, b SlicePodRef) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// state is a short, human-sized summary of one object's status.
func state(kind string, obj map[string]any) string {
	switch kind {
	case "Pod":
		return podState(obj)
	case "Deployment", "StatefulSet", "ReplicaSet":
		desired, found, _ := unstructured.NestedInt64(obj, "spec", "replicas")
		if !found {
			desired = 1
		}
		ready, _, _ := unstructured.NestedInt64(obj, "status", "readyReplicas")
		return fmt.Sprintf("%d/%d ready", ready, desired)
	case "DaemonSet":
		desired, _, _ := unstructured.NestedInt64(obj, "status", "desiredNumberScheduled")
		ready, _, _ := unstructured.NestedInt64(obj, "status", "numberReady")
		return fmt.Sprintf("%d/%d ready", ready, desired)
	case "Job":
		active, _, _ := unstructured.NestedInt64(obj, "status", "active")
		done, _, _ := unstructured.NestedInt64(obj, "status", "succeeded")
		failed, _, _ := unstructured.NestedInt64(obj, "status", "failed")
		return fmt.Sprintf("%d active, %d succeeded, %d failed", active, done, failed)
	case "CronJob":
		if suspended, _, _ := unstructured.NestedBool(obj, "spec", "suspend"); suspended {
			return "suspended"
		}
	}
	return ""
}

func podState(obj map[string]any) string {
	phase, _, _ := unstructured.NestedString(obj, "status", "phase")
	parts := []string{phase}
	if _, terminating, _ := unstructured.NestedString(obj, "metadata", "deletionTimestamp"); terminating {
		parts = append(parts, "terminating")
	}
	statuses, _, _ := unstructured.NestedSlice(obj, "status", "containerStatuses")
	spec, _, _ := unstructured.NestedSlice(obj, "spec", "containers")
	total := max(len(statuses), len(spec))
	ready, restarts, reason := 0, int64(0), ""
	for _, s := range statuses {
		cs, _ := s.(map[string]any)
		if ok, _, _ := unstructured.NestedBool(cs, "ready"); ok {
			ready++
		}
		n, _, _ := unstructured.NestedInt64(cs, "restartCount")
		restarts += n
		if reason == "" {
			reason, _, _ = unstructured.NestedString(cs, "state", "waiting", "reason")
		}
		if reason == "" {
			reason, _, _ = unstructured.NestedString(cs, "state", "terminated", "reason")
		}
	}
	parts = append(parts, fmt.Sprintf("%d/%d ready", ready, total))
	if restarts > 0 {
		parts = append(parts, fmt.Sprintf("%d restarts", restarts))
	}
	if reason != "" {
		parts = append(parts, reason)
	}
	return strings.Join(parts, ", ")
}
