package attribution_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/attribution"
)

func TestAttribution(t *testing.T) {
	pod := session.ObjectRef{APIGroup: "", Kind: "Pod", Namespace: "payments", Name: "api-1"}
	node := session.ObjectRef{APIGroup: "", Kind: "Node", Namespace: "stale", Name: "n1"}
	tests := []struct {
		name string
		got  api.Attribution
		want api.Attribution
	}{
		{"get of a namespaced object", attribution.Object(pod, true),
			api.Attribution{Namespaces: []string{"payments"}, Objects: []session.ObjectRef{pod}}},
		{"get of a cluster-scoped object has no namespace", attribution.Object(node, false),
			api.Attribution{Namespaces: []string{}, Objects: []session.ObjectRef{{Kind: "Node", Name: "n1"}}}},
		{"list of a namespaced kind in a namespace", attribution.List(true, "payments"),
			api.Attribution{Namespaces: []string{"payments"}, Objects: []session.ObjectRef{}}},
		{"list of a namespaced kind in every namespace", attribution.List(true, ""),
			api.Attribution{Namespaces: []string{}, ClusterWide: true, Objects: []session.ObjectRef{}}},
		{"list of a cluster-scoped kind", attribution.List(false, ""),
			api.Attribution{Namespaces: []string{}, Objects: []session.ObjectRef{}}},
		{"a namespaced object with no namespace is cluster-wide", attribution.Object(session.ObjectRef{Kind: "Pod", Name: "x"}, true),
			api.Attribution{Namespaces: []string{}, ClusterWide: true, Objects: []session.ObjectRef{{Kind: "Pod", Name: "x"}}}},
		{"discovery reads no instance", attribution.None(),
			api.Attribution{Namespaces: []string{}, Objects: []session.ObjectRef{}}},
		{"namespaces sorted and unique", attribution.New([]string{"b", "a", "b"}, false, nil),
			api.Attribution{Namespaces: []string{"a", "b"}, Objects: []session.ObjectRef{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !reflect.DeepEqual(tt.got, tt.want) {
				t.Errorf("got %+v, want %+v", tt.got, tt.want)
			}
		})
	}
}

func TestAttributionMarshalsArraysNotNull(t *testing.T) {
	b, _ := json.Marshal(attribution.None())
	if string(b) != `{"namespaces":[],"clusterWide":false,"objects":[]}` {
		t.Errorf("json = %s", b)
	}
}
