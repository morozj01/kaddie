package propose_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

type got struct {
	Outcome  string `json:"outcome"`
	Proposal struct {
		Kind     string `json:"kind"`
		Metadata map[string]any
		Spec     map[string]any
		Status   map[string]any
	} `json:"proposal"`
}

func TestGetProposalReturnsTheRedactedObjectAndItsOutcome(t *testing.T) {
	p := existing(t, "proposal-abc12", func(p *v1alpha1.SREProposal) {
		p.Spec.Justification = "the password is hunter2"
		p.ManagedFields = nil
		execution("Executed")(p)
		p.Status.Execution.Results = []v1alpha1.RequestResult{{Outcome: "Succeeded", Message: "ok"}}
	})
	r := newRig(t, withObjects(p))
	res, e := r.call("get_proposal", `{"name":"proposal-abc12"}`)
	if e != nil {
		t.Fatal(e)
	}
	if res.ContentType != "application/json" {
		t.Errorf("content type %q", res.ContentType)
	}
	if strings.Contains(res.Content, "hunter2") || !strings.Contains(res.Content, "<redacted:x:00000000>") {
		t.Errorf("not redacted: %s", res.Content)
	}
	var g got
	if err := json.Unmarshal([]byte(res.Content), &g); err != nil {
		t.Fatal(err)
	}
	if g.Outcome != "Executed" || g.Proposal.Kind != "SREProposal" || g.Proposal.Metadata["name"] != "proposal-abc12" || g.Proposal.Status["execution"] == nil {
		t.Errorf("result = %s", res.Content)
	}
	if _, has := g.Proposal.Metadata["managedFields"]; has {
		t.Error("managedFields are returned")
	}
	if strings.Join(res.Namespaces, ",") != "payments" || res.ClusterWide {
		t.Errorf("attribution = %+v, want the namespace of the requests", res.Attribution)
	}
}

func TestGetProposalOutcomes(t *testing.T) {
	now := t0.Add(3 * time.Hour)
	tests := []struct {
		name   string
		mutate func(*v1alpha1.SREProposal)
		expiry time.Duration
		want   string
	}{
		{"open", nil, 0, "Open"},
		{"open, never expiring however old", nil, 0, "Open"},
		{"expired", nil, time.Hour, "Expired"},
		{"dismissed", execution("Dismissed"), time.Hour, "Dismissed"},
		{"failed", execution("Failed"), 0, "Failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, withExpiry(tt.expiry, now), withObjects(existing(t, "proposal-x", tt.mutate)))
			res, e := r.call("get_proposal", `{"name":"proposal-x"}`)
			if e != nil {
				t.Fatal(e)
			}
			var g got
			_ = json.Unmarshal([]byte(res.Content), &g)
			if g.Outcome != tt.want {
				t.Errorf("outcome = %s, want %s", g.Outcome, tt.want)
			}
		})
	}
}

func TestGetProposalOfAnAbsentNameIsNotFound(t *testing.T) {
	r := newRig(t)
	_, e := r.call("get_proposal", `{"name":"proposal-nope"}`)
	if e == nil || e.Reason != api.ReasonNotFound || !strings.Contains(e.Message, "proposal-nope") {
		t.Fatalf("got %v, want NotFound", e)
	}
}

func TestGetProposalReadsLiveFromTheProposalNamespaceOnly(t *testing.T) {
	var seen []string
	r := newRig(t, withObjects(existing(t, "proposal-x", nil)), withInterceptor(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, o ...client.GetOption) error {
			seen = append(seen, key.Namespace+"/"+key.Name)
			return c.Get(ctx, key, obj, o...)
		},
	}))
	if _, e := r.call("get_proposal", `{"name":"proposal-x"}`); e != nil {
		t.Fatal(e)
	}
	if len(seen) != 1 || seen[0] != "kaddie-system/proposal-x" {
		t.Errorf("gets = %v", seen)
	}
}

func TestGetProposalRedactionFailureDropsTheResult(t *testing.T) {
	r := newRig(t, withObjects(existing(t, "proposal-x", nil)))
	r.d.Redactor = failingRedactor{}
	for _, b := range proposeTools(r.d) {
		if b.Def.WireName != "get_proposal" {
			continue
		}
		res, err := b.Handle(context.Background(), callOf(`{"name":"proposal-x"}`))
		if err == nil || res.Content != "" {
			t.Fatalf("got %+v, %v", res, err)
		}
	}
}
