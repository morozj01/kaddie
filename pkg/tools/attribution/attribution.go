// Package attribution works out which namespaces and objects a call read
// (kaddie-tools tab §11, base §10.2). kaddie-tools, not the agent, states it;
// the agent copies it into the tool_call record and kaddie-sessions uses it
// for the visibility check. When in doubt the answer is clusterWide.
package attribution

import (
	"encoding/json"
	"slices"

	"github.com/morozj01/kaddie/pkg/apis/v1alpha1"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/tools/api"
)

// None is a call that read no instance: discovery and type descriptions.
func None() api.Attribution { return New(nil, false, nil) }

// ClusterWide is a read the namespace check can't narrow.
func ClusterWide() api.Attribution { return New(nil, true, nil) }

// Object is a read of one named object. A namespaced object is attributed to
// its namespace; a cluster-scoped one (nodes, namespaces, storage classes)
// to none, since every operator may see those (harness §2.4).
func Object(ref session.ObjectRef, namespaced bool) api.Attribution {
	if !namespaced {
		ref.Namespace = ""
		return New(nil, false, []session.ObjectRef{ref})
	}
	if ref.Namespace == "" {
		return New(nil, true, []session.ObjectRef{ref})
	}
	return New([]string{ref.Namespace}, false, []session.ObjectRef{ref})
}

// List is a read of the objects of one kind. A namespaced kind with no
// namespace is cluster-wide.
func List(namespaced bool, namespace string) api.Attribution {
	switch {
	case !namespaced:
		return None()
	case namespace == "":
		return ClusterWide()
	}
	return New([]string{namespace}, false, nil)
}

// Proposal is a read of an SREProposal. Every proposal lives in
// kaddie-system, so it is attributed to the namespaces its requests name
// (kaddie-tools tab §11), whichever tool read it.
func Proposal(spec *v1alpha1.SREProposalSpec) api.Attribution {
	var ns []string
	if spec.API != nil {
		for _, r := range spec.API.Requests {
			if r.Namespace != "" {
				ns = append(ns, r.Namespace)
			}
			if r.Resource == "namespaces" && r.APIVersion == "v1" && r.Name != "" {
				ns = append(ns, r.Name)
			}
			if r.Verb == v1alpha1.RequestVerbCreate {
				var body struct {
					Metadata struct {
						Namespace string `json:"namespace"`
					} `json:"metadata"`
				}
				if json.Unmarshal([]byte(r.Body), &body) == nil && body.Metadata.Namespace != "" {
					ns = append(ns, body.Metadata.Namespace)
				}
			}
		}
	}
	return New(ns, false, nil)
}

// New normalises an attribution: namespaces sorted and unique, and no nil
// slice, so the JSON always has arrays.
func New(namespaces []string, clusterWide bool, objects []session.ObjectRef) api.Attribution {
	ns := slices.Clone(namespaces)
	slices.Sort(ns)
	ns = slices.Compact(ns)
	if ns == nil {
		ns = []string{}
	}
	objs := slices.Clone(objects)
	if objs == nil {
		objs = []session.ObjectRef{}
	}
	return api.Attribution{Namespaces: ns, ClusterWide: clusterWide, Objects: objs}
}
