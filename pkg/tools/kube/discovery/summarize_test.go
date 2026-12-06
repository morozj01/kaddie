package discovery

import (
	"encoding/json"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

const openAPIDoc = `{
 "components": {"schemas": {
  "io.k8s.api.apps.v1.Deployment": {
    "type": "object",
    "description": "Deployment enables declarative updates. More text here.",
    "x-kubernetes-group-version-kind": [{"group":"apps","version":"v1","kind":"Deployment"}],
    "properties": {
      "apiVersion": {"type":"string","description":"APIVersion defines the schema."},
      "metadata": {"allOf":[{"$ref":"#/components/schemas/io.k8s.meta.ObjectMeta"}],"description":"Standard object metadata."},
      "spec": {"allOf":[{"$ref":"#/components/schemas/io.k8s.api.apps.v1.DeploymentSpec"}],"description":"Specification of the desired behavior."}
    }
  },
  "io.k8s.meta.ObjectMeta": {"type":"object","properties":{"name":{"type":"string"},"managedFields":{"type":"array","items":{"type":"object"}}}},
  "io.k8s.api.apps.v1.DeploymentSpec": {
    "type":"object","required":["selector"],
    "properties":{
      "replicas":{"type":"integer","format":"int32","description":"Number of desired pods. Defaults to 1."},
      "strategy":{"type":"object","properties":{"type":{"type":"string","enum":["Recreate","RollingUpdate"]}}},
      "selfRef":{"$ref":"#/components/schemas/io.k8s.api.apps.v1.DeploymentSpec"}
    }
  }
 }}
}`

func TestSummarizeOpenAPI_FollowsRefsDropsMetadataAndBoundsDepth(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(openAPIDoc), &doc); err != nil {
		t.Fatal(err)
	}
	got, _, err := summarizeOpenAPI(doc, Type{Group: "apps", Version: "v1", Kind: "Deployment"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	s := string(b)
	for _, want := range []string{
		`"description":"Deployment enables declarative updates."`,
		`"replicas":{"description":"Number of desired pods.","format":"int32","type":"integer"}`,
		`"required":["selector"]`,
		`"enum":["Recreate","RollingUpdate"]`,
		`"metadata":{"description":"Standard object metadata.","type":"object"}`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %s\n%s", want, s)
		}
	}
	if strings.Contains(s, "managedFields") {
		t.Error("metadata was expanded")
	}
	if len(s) > 4000 {
		t.Errorf("a self-referencing schema produced %d bytes", len(s))
	}
}

func TestSummarizeOpenAPI_UnknownKind(t *testing.T) {
	if _, _, err := summarizeOpenAPI(map[string]any{}, Type{Kind: "X"}); err == nil {
		t.Fatal("no error for a kind the document lacks")
	}
}

func TestCRDSchemaPicksTheVersionAndItsColumns(t *testing.T) {
	versions := []apiextensionsv1.CustomResourceDefinitionVersion{
		{Name: "v1", Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
			Type: "object", Properties: map[string]apiextensionsv1.JSONSchemaProps{"old": {Type: "string"}}}}},
		{Name: "v2",
			AdditionalPrinterColumns: []apiextensionsv1.CustomResourceColumnDefinition{{Name: "Size", Type: "integer", JSONPath: ".spec.size"}},
			Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
				Type: "object", Properties: map[string]apiextensionsv1.JSONSchemaProps{"spec": {Type: "object", Description: "Desired state. More."}}}}},
	}
	got, cols, err := crdSchema(versions, "v2")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), `"spec":{"description":"Desired state.","type":"object"}`) || strings.Contains(string(b), "old") {
		t.Errorf("summary = %s", b)
	}
	if len(cols) != 1 || cols[0].JSONPath != ".spec.size" {
		t.Errorf("columns = %+v", cols)
	}
	if _, _, err := crdSchema(versions, "v3"); err == nil {
		t.Error("no error for a version the CRD doesn't serve")
	}
}
