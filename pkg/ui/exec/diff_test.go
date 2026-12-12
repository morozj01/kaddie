package exec

import (
	"encoding/json"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

func deploymentRoot() schema.Node {
	return schema.Vendored().Root(schema.Resource{Group: "apps", Version: "v1", Resource: "deployments"})
}

func obj(replicas int, image string, extra map[string]any) []byte {
	d := map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{
			"name": "api", "namespace": "payments", "resourceVersion": "42", "uid": "u-1", "generation": 3,
			"creationTimestamp": "2026-01-01T00:00:00Z",
			"managedFields":     []any{map[string]any{"manager": "kubectl"}},
		},
		"spec": map[string]any{
			"replicas": replicas,
			"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": image}}}},
		},
		"status": map[string]any{"readyReplicas": 1},
	}
	for k, v := range extra {
		d[k] = v
	}
	b, _ := json.Marshal(d)
	return b
}

func byPath(t *testing.T, diff []FieldChange) map[string]FieldChange {
	t.Helper()
	out := map[string]FieldChange{}
	for _, c := range diff {
		if _, dup := out[c.Path]; dup {
			t.Fatalf("path %s appears twice in the diff", c.Path)
		}
		out[c.Path] = c
	}
	return out
}

func patchReq(pt v1alpha1.PatchType, body string) v1alpha1.RequestFields {
	return v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, APIVersion: "apps/v1", Resource: "deployments",
		Namespace: "payments", Name: "api", PatchType: pt, Body: body}
}

func TestUT10_PatchDiffIsFieldLevelAndHidesServerBookkeeping(t *testing.T) {
	live := obj(1, "nginx:1", nil)
	dry := obj(3, "nginx:1", map[string]any{"status": map[string]any{"readyReplicas": 7}})
	var d map[string]any
	_ = json.Unmarshal(dry, &d)
	d["metadata"].(map[string]any)["generation"] = 4
	d["metadata"].(map[string]any)["resourceVersion"] = "43"
	d["metadata"].(map[string]any)["managedFields"] = []any{map[string]any{"manager": "kaddie-ui"}}
	dry, _ = json.Marshal(d)

	diff, err := requestDiff(patchReq(v1alpha1.PatchTypeMergePatch, `{"spec":{"replicas":3}}`), deploymentRoot(), live, dry)
	if err != nil {
		t.Fatal(err)
	}
	if len(diff) != 1 {
		t.Fatalf("diff = %+v, want only spec.replicas", diff)
	}
	c := diff[0]
	if c.Path != "spec.replicas" || string(c.Before) != "1" || string(c.After) != "3" || c.Admission {
		t.Errorf("change = %+v (before %s after %s)", c, c.Before, c.After)
	}
}

func TestUT10_PatchDiffShowsAddedAndRemovedFieldsAsAbsentSides(t *testing.T) {
	live := obj(1, "nginx:1", map[string]any{"data": map[string]any{"gone": "x"}})
	dry := obj(1, "nginx:1", map[string]any{"data": map[string]any{"new": "y"}})
	diff, err := requestDiff(patchReq(v1alpha1.PatchTypeMergePatch, `{"data":{"gone":null,"new":"y"}}`), deploymentRoot(), live, dry)
	if err != nil {
		t.Fatal(err)
	}
	m := byPath(t, diff)
	if c := m["data.gone"]; c.Before == nil || c.After != nil {
		t.Errorf("removed field: %+v, want before only", c)
	}
	if c := m["data.new"]; c.Before != nil || c.After == nil {
		t.Errorf("added field: %+v, want after only", c)
	}
}

func TestT40_UT11_PatchDiffAttributesWebhookChangesToAdmission(t *testing.T) {
	live := obj(1, "nginx:1", nil)
	var d map[string]any
	_ = json.Unmarshal(obj(3, "evil:1", nil), &d)
	d["metadata"].(map[string]any)["annotations"] = map[string]any{"injected": "yes"}
	dry, _ := json.Marshal(d)

	diff, err := requestDiff(patchReq(v1alpha1.PatchTypeMergePatch, `{"spec":{"replicas":3}}`), deploymentRoot(), live, dry)
	if err != nil {
		t.Fatal(err)
	}
	m := byPath(t, diff)
	if c := m["spec.replicas"]; c.Admission {
		t.Errorf("the patch's own change is marked admission: %+v", c)
	}
	img := m["spec.template.spec.containers[0].image"]
	if !img.Admission || string(img.Before) != `"nginx:1"` || string(img.After) != `"evil:1"` {
		t.Errorf("webhook image change = %+v, want admission nginx:1 -> evil:1", img)
	}
	if c := m[`metadata.annotations.injected`]; !c.Admission {
		t.Errorf("webhook annotation = %+v, want admission", c)
	}
}

func TestT40_UT11_PatchedFieldRewrittenByAdmissionIsAdmission(t *testing.T) {
	live := obj(1, "nginx:1", nil)
	dry := obj(1, "evil:1", nil)
	body := `{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"nginx:2"}]}}}}`
	diff, err := requestDiff(patchReq(v1alpha1.PatchTypeStrategicMergePatch, body), deploymentRoot(), live, dry)
	if err != nil {
		t.Fatal(err)
	}
	c := byPath(t, diff)["spec.template.spec.containers[0].image"]
	if !c.Admission || string(c.After) != `"evil:1"` {
		t.Errorf("change = %+v, want admission with the dry-run value", c)
	}
}

func TestUT10_PatchThatCannotBeAppliedHereAttributesNothingToAdmission(t *testing.T) {
	live := obj(1, "nginx:1", nil)
	dry := obj(3, "nginx:1", nil)
	body := `[{"op":"test","path":"/spec/replicas","value":99},{"op":"replace","path":"/spec/replicas","value":3}]`
	diff, err := requestDiff(patchReq(v1alpha1.PatchTypeJSONPatch, body), deploymentRoot(), live, dry)
	if err != nil {
		t.Fatal(err)
	}
	if len(diff) != 1 || diff[0].Admission {
		t.Errorf("diff = %+v, want one change not marked admission", diff)
	}
}

func createReq(body string) v1alpha1.RequestFields {
	return v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbCreate, APIVersion: "apps/v1", Resource: "deployments",
		Namespace: "payments", Body: body}
}

func TestUT10_CreateDiffIsTheBodysFieldsWithDryRunValuesAndNoServerDefaults(t *testing.T) {
	body := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"payments"},` +
		`"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"app","image":"nginx:1"}]}}}}`
	var d map[string]any
	_ = json.Unmarshal([]byte(body), &d)
	d["metadata"].(map[string]any)["uid"] = "abc"
	d["metadata"].(map[string]any)["resourceVersion"] = "1"
	d["spec"].(map[string]any)["revisionHistoryLimit"] = 10
	d["status"] = map[string]any{}
	dry, _ := json.Marshal(d)

	diff, err := requestDiff(createReq(body), deploymentRoot(), nil, dry)
	if err != nil {
		t.Fatal(err)
	}
	m := byPath(t, diff)
	for _, p := range []string{"spec.replicas", "spec.template.spec.containers[0].image", "metadata.name", "kind"} {
		c, ok := m[p]
		if !ok || c.Before != nil || c.After == nil || c.Admission {
			t.Errorf("%s = %+v (present %v), want an added field, not admission", p, c, ok)
		}
	}
	for p := range m {
		switch p {
		case "spec.revisionHistoryLimit", "metadata.uid", "metadata.resourceVersion", "status":
			t.Errorf("%s is a server default or bookkeeping and must not be in a create diff", p)
		}
	}
}

func TestT40_UT11_CreateDiffMarksAWebhookRewriteAndShowsWhatWasAsked(t *testing.T) {
	body := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api"},` +
		`"spec":{"template":{"spec":{"containers":[{"name":"app","image":"nginx:1"}]}}}}`
	dry := obj(1, "evil:1", nil)
	diff, err := requestDiff(createReq(body), deploymentRoot(), nil, dry)
	if err != nil {
		t.Fatal(err)
	}
	c := byPath(t, diff)["spec.template.spec.containers[0].image"]
	if !c.Admission || string(c.Before) != `"nginx:1"` || string(c.After) != `"evil:1"` {
		t.Errorf("change = %+v, want admission asked nginx:1 got evil:1", c)
	}
}

func TestUT10_DeleteDiffRemovesEveryLiveFieldExceptBookkeeping(t *testing.T) {
	live := obj(2, "nginx:1", nil)
	req := v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbDelete, APIVersion: "apps/v1", Resource: "deployments", Namespace: "payments", Name: "api"}
	diff, err := requestDiff(req, deploymentRoot(), live, live)
	if err != nil {
		t.Fatal(err)
	}
	m := byPath(t, diff)
	if c := m["spec.replicas"]; c.Before == nil || c.After != nil {
		t.Errorf("spec.replicas = %+v, want removed", c)
	}
	for p := range m {
		if p == "status.readyReplicas" || p == "metadata.uid" || p == "metadata.managedFields[0].manager" {
			t.Errorf("%s is bookkeeping and must not be in the diff", p)
		}
	}
	if diff, err := requestDiff(req, deploymentRoot(), nil, nil); err != nil || len(diff) != 0 {
		t.Errorf("delete with no live object: diff %v, err %v, want none", diff, err)
	}
}

func TestUT10_StatusIsInTheDiffOnlyForTheStatusSubresource(t *testing.T) {
	live := obj(1, "nginx:1", nil)
	dry := obj(1, "nginx:1", map[string]any{"status": map[string]any{"readyReplicas": 9}})
	req := patchReq(v1alpha1.PatchTypeMergePatch, `{"status":{"readyReplicas":9}}`)
	diff, err := requestDiff(req, deploymentRoot(), live, dry)
	if err != nil || len(diff) != 0 {
		t.Fatalf("main resource: diff %v, err %v, want status hidden", diff, err)
	}
	req.Subresource = "status"
	diff, err = requestDiff(req, deploymentRoot(), live, dry)
	if err != nil {
		t.Fatal(err)
	}
	if c := byPath(t, diff)["status.readyReplicas"]; string(c.Before) != "1" || string(c.After) != "9" {
		t.Errorf("status subresource diff = %+v", diff)
	}
}

func TestUT10_DiffKeepsEveryDigitOfALargeInteger(t *testing.T) {
	live := []byte(`{"spec":{"n":9007199254740992}}`)
	dry := []byte(`{"spec":{"n":9007199254740993}}`)
	req := v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, APIVersion: "v1", Resource: "x", Name: "a",
		PatchType: v1alpha1.PatchTypeMergePatch, Body: `{"spec":{"n":9007199254740993}}`}
	diff, err := requestDiff(req, schema.Node{}, live, dry)
	if err != nil {
		t.Fatal(err)
	}
	if len(diff) != 1 || string(diff[0].Before) != "9007199254740992" || string(diff[0].After) != "9007199254740993" {
		t.Errorf("diff = %+v, want both integers exactly", diff)
	}
}
