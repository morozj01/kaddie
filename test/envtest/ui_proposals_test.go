//go:build envtest

package envtest

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
)

func (r *uiRig) get(t *testing.T, token, path string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.srv.URL+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := r.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (r *uiRig) listPage(t *testing.T, token, query string) uiexec.ProposalListResponse {
	t.Helper()
	status, b := r.get(t, token, "/api/proposals"+query)
	if status != http.StatusOK {
		t.Fatalf("list %q: status %d: %s", query, status, b)
	}
	var l uiexec.ProposalListResponse
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatalf("list: %v: %s", err, b)
	}
	return l
}

func errorCode(b []byte) string {
	var env struct{ Error struct{ Code string } }
	_ = json.Unmarshal(b, &env)
	return env.Error.Code
}

func deploymentCreate(ns, name string) v1.APIRequest {
	dep := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"` + name + `","namespace":"` + ns + `"},` +
		`"spec":{"selector":{"matchLabels":{"a":"b"}},"template":{"metadata":{"labels":{"a":"b"}},"spec":{"containers":[{"name":"c","image":"example.com/c:1"}]}}}}`
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Body: dep}}
}

// T11: a proposal created straight against the API, never through
// kaddie-tools, so it has no riskExplanation, is flagged by the list and by
// the get, as the viewer, with no preview and no dry run (ui §5.6).
func TestT11_DirectlyCreatedProposalIsFlaggedByListAndGet(t *testing.T) {
	rig := newUIRig(t, "listflag", nil)
	token, _ := uiOperator(t, "listflag", operatorRules()...)
	risky := createProposal(t, deploymentCreate(rig.ns, "direct"))
	calm := createProposal(t, cmCreate(rig.ns, "calm", "1"))
	if risky.Spec.RiskExplanation != "" {
		t.Fatal("the fixture must carry no stored risk signal")
	}

	before := rig.counter(t, "kaddie_ui_high_risk_total", "type", "Api", "reason", string(proposal.WorkloadField))
	mark := rig.rec.mark()
	views := map[string]uiexec.ProposalView{}
	for q := "?limit=100"; ; {
		l := rig.listPage(t, token, q)
		for _, it := range l.Items {
			views[it.Proposal.Name] = it
		}
		if l.Continue == "" {
			break
		}
		q = "?limit=100&continue=" + l.Continue
	}
	calls := rig.rec.since(mark)

	got := views[risky.Name]
	if !got.HighRisk || len(got.Static) == 0 || got.Static[0].Reason != proposal.WorkloadField || got.Proposal.UID != risky.UID {
		t.Fatalf("the directly created proposal in the list = %+v", got)
	}
	if v := views[calm.Name]; v.HighRisk || v.Static == nil || len(v.Static) != 0 {
		t.Errorf("the harmless proposal in the list = %+v", v)
	}

	status, b := rig.get(t, token, "/api/proposals/"+risky.Name)
	if status != http.StatusOK {
		t.Fatalf("get: status %d: %s", status, b)
	}
	var one uiexec.ProposalView
	if err := json.Unmarshal(b, &one); err != nil {
		t.Fatal(err)
	}
	if !one.HighRisk || len(one.Static) == 0 || one.Static[0].Reason != proposal.WorkloadField || one.Proposal.Name != risky.Name {
		t.Errorf("get = %+v", one)
	}
	status, b = rig.get(t, token, "/api/proposals/"+calm.Name)
	var oneCalm uiexec.ProposalView
	if status != http.StatusOK || json.Unmarshal(b, &oneCalm) != nil || oneCalm.HighRisk {
		t.Errorf("get of the harmless proposal: status %d: %s", status, b)
	}

	if w := writesOf(calls); len(w) != 0 {
		t.Errorf("listing wrote: %+v", w)
	}
	if d := dryRunWritesOf(calls); len(d) != 0 {
		t.Errorf("listing made dry runs: %+v", d)
	}
	for _, c := range calls {
		if c.Method != http.MethodGet || strings.Contains(c.Path, "sreconfigs") {
			t.Errorf("unexpected call %s", c)
		}
	}
	assertViewerCallsOnly(t, token, calls)

	after := rig.counter(t, "kaddie_ui_high_risk_total", "type", "Api", "reason", string(proposal.WorkloadField))
	if after-before != 1 {
		t.Errorf("kaddie_ui_high_risk_total{Api,WorkloadField} rose by %v over one listing and two gets, want 1", after-before)
	}
	rig.get(t, token, "/api/proposals/"+risky.Name)
	if again := rig.counter(t, "kaddie_ui_high_risk_total", "type", "Api", "reason", string(proposal.WorkloadField)); again != after {
		t.Errorf("a get moved the metric from %v to %v", after, again)
	}
}

func TestT11_ListPagesThroughTheAPIServer(t *testing.T) {
	rig := newUIRig(t, "listpage", nil)
	token, _ := uiOperator(t, "listpage", operatorRules()...)
	want := map[string]bool{}
	for _, n := range []string{"pg-a", "pg-b", "pg-c"} {
		want[createProposal(t, deploymentCreate(rig.ns, n)).Name] = true
	}

	seen := map[string]int{}
	pages, cont := 0, ""
	for {
		q := "?limit=1"
		if cont != "" {
			q += "&continue=" + cont
		}
		l := rig.listPage(t, token, q)
		pages++
		if len(l.Items) > 1 {
			t.Fatalf("page of %d items for limit=1", len(l.Items))
		}
		for _, it := range l.Items {
			seen[it.Proposal.Name]++
			if want[it.Proposal.Name] && !it.HighRisk {
				t.Errorf("%s on page %d is not flagged", it.Proposal.Name, pages)
			}
		}
		if cont = l.Continue; cont == "" {
			break
		}
	}
	for n := range want {
		if seen[n] != 1 {
			t.Errorf("%s listed %d times over %d pages", n, seen[n], pages)
		}
	}
	if pages < 3 {
		t.Errorf("%d pages for at least 3 proposals at limit=1", pages)
	}

	if status, b := rig.get(t, token, "/api/proposals?limit=1&continue=not-a-token"); status != http.StatusBadRequest || errorCode(b) != "BadRequest" {
		t.Errorf("a bad continue token: status %d: %s", status, b)
	}
}

// The viewer's own RBAC decides what they can list (U1, U2).
func TestT11_ListAndGetAreTheViewersOwnRead(t *testing.T) {
	rig := newUIRig(t, "listrbac", nil)
	p := createProposal(t, deploymentCreate(rig.ns, "rbac"))
	noList, _ := uiOperator(t, "listrbac-nolist", rule("kaddie.org", []string{"get"}, "sreproposals"))
	nothing, _ := uiOperator(t, "listrbac-none", rule("", []string{"get"}, "configmaps"))
	full, _ := uiOperator(t, "listrbac-full", operatorRules()...)

	if status, b := rig.get(t, noList, "/api/proposals"); status != http.StatusForbidden || errorCode(b) != "Forbidden" {
		t.Errorf("list without list on sreproposals: status %d: %s", status, b)
	}
	if status, b := rig.get(t, noList, "/api/proposals/"+p.Name); status != http.StatusOK {
		t.Errorf("get with get: status %d: %s", status, b)
	}
	if status, b := rig.get(t, nothing, "/api/proposals/"+p.Name); status != http.StatusForbidden || errorCode(b) != "Forbidden" {
		t.Errorf("get without get: status %d: %s", status, b)
	}
	if status, b := rig.get(t, full, "/api/proposals/does-not-exist"); status != http.StatusNotFound || errorCode(b) != "NotFound" {
		t.Errorf("get of a missing proposal: status %d: %s", status, b)
	}
	for _, path := range []string{"/api/proposals", "/api/proposals/" + p.Name} {
		if status, b := rig.get(t, "", path); status != http.StatusUnauthorized || errorCode(b) != "Unauthenticated" {
			t.Errorf("%s without a token: status %d: %s", path, status, b)
		}
		if status, b := rig.get(t, "not-a-token", path); status != http.StatusUnauthorized || errorCode(b) != "Unauthenticated" || strings.Contains(string(b), "not-a-token") {
			t.Errorf("%s with a rejected token: status %d: %s", path, status, b)
		}
	}
	if n := rig.counter(t, "kaddie_ui_high_risk_total", "type", "Api"); n != 0 {
		t.Errorf("a denied or empty read counted %v high-risk proposals", n)
	}
}
