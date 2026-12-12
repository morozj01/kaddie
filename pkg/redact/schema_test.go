package redact_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/redact"
)

func TestT32_SchemaTargetsFromTheCRD(t *testing.T) {
	f, out := redactFixture(t, "widget")
	for _, path := range []string{
		"spec.dbconn",            // format: password under a plain name
		"spec.payload",           // format: byte
		"spec.adminPassword",     // strong property name
		"spec.credentials.user1", // under a strong name, through additionalProperties
		"spec.credentials.user2",
		"spec.apiKey[0]", // under a strong name, through items
		"spec.apiKey[1]",
		"status.sessionToken",
	} {
		got, ok := mustLookup(t, out, path).(string)
		if !ok || !strings.HasPrefix(got, "<redacted:schema:") {
			t.Errorf("%s = %q, want a schema tag", path, got)
		}
	}
	// A subtree under x-kubernetes-preserve-unknown-fields has no schema; the
	// walker covers it.
	if got := mustLookup(t, out, "spec.free.inner.password").(string); !strings.HasPrefix(got, "<redacted:key:") {
		t.Errorf("spec.free.inner.password = %q, want a walker tag", got)
	}
	for _, path := range f.keeps {
		want := mustLookup(t, f.obj, path)
		if got := mustLookup(t, out, path); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v: reference fields and plain fields are never targets", path, got, want)
		}
	}
}

// countingCRDs serves one mutable CRD for Widget and counts the lookups.
type countingCRDs struct {
	crd   *apiextensionsv1.CustomResourceDefinition
	calls int
}

func (c *countingCRDs) CRD(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
	c.calls++
	return c.crd, nil
}

func widgetCRD(resourceVersion string, format string) *apiextensionsv1.CustomResourceDefinition {
	crd := &apiextensionsv1.CustomResourceDefinition{}
	crd.ResourceVersion = resourceVersion
	crd.Spec.Versions = []apiextensionsv1.CustomResourceDefinitionVersion{{
		Name: "v1",
		Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
			Type: "object",
			Properties: map[string]apiextensionsv1.JSONSchemaProps{
				"spec": {Type: "object", Properties: map[string]apiextensionsv1.JSONSchemaProps{
					"dbconn": {Type: "string", Format: format},
				}},
			},
		}},
	}}
	return crd
}

func redactDBConn(t *testing.T, r *redact.Redactor) string {
	t.Helper()
	out, err := r.RedactObject(ctx, widgetGVK, map[string]any{"spec": map[string]any{"dbconn": "plain-conn"}})
	if err != nil {
		t.Fatal(err)
	}
	return mustLookup(t, out, "spec.dbconn").(string)
}

func TestT32_TargetsAreCachedPerCRDResourceVersion(t *testing.T) {
	crds := &countingCRDs{crd: widgetCRD("1", "password")}
	r := newRedactor(t, crds)

	if got := redactDBConn(t, r); !strings.HasPrefix(got, "<redacted:schema:") {
		t.Fatalf("dbconn = %q, want a schema tag", got)
	}
	// The schema changes without a new resourceVersion: the cached targets
	// stand.
	crds.crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["dbconn"] = apiextensionsv1.JSONSchemaProps{Type: "string"}
	if got := redactDBConn(t, r); !strings.HasPrefix(got, "<redacted:schema:") {
		t.Errorf("dbconn = %q: the cache was not used for an unchanged resourceVersion", got)
	}
	// A new resourceVersion rebuilds them.
	crds.crd.ResourceVersion = "2"
	if got := redactDBConn(t, r); got != "plain-conn" {
		t.Errorf("dbconn = %q: the cache was not invalidated by a new resourceVersion", got)
	}
	if crds.calls != 3 {
		t.Errorf("CRD() called %d times, want once per read to learn the resourceVersion", crds.calls)
	}
}

func TestT32_TargetsOfACRDWithoutAResourceVersionAreNotCached(t *testing.T) {
	crds := &countingCRDs{crd: widgetCRD("", "password")}
	r := newRedactor(t, crds)
	if got := redactDBConn(t, r); !strings.HasPrefix(got, "<redacted:schema:") {
		t.Fatalf("dbconn = %q", got)
	}
	crds.crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["dbconn"] = apiextensionsv1.JSONSchemaProps{Type: "string"}
	if got := redactDBConn(t, r); got != "plain-conn" {
		t.Errorf("dbconn = %q: targets were cached with no resourceVersion to key them", got)
	}
}

func TestT32_UnusableCRDSchemaFailsTheRead(t *testing.T) {
	tuple := widgetCRD("1", "")
	tuple.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["dbconn"] = apiextensionsv1.JSONSchemaProps{
		Type:  "array",
		Items: &apiextensionsv1.JSONSchemaPropsOrArray{JSONSchemas: []apiextensionsv1.JSONSchemaProps{{Type: "string"}}},
	}
	noSchema := widgetCRD("1", "")
	noSchema.Spec.Versions[0].Schema = nil
	emptySchema := widgetCRD("1", "")
	emptySchema.Spec.Versions[0].Schema.OpenAPIV3Schema = nil
	otherVersion := widgetCRD("1", "")
	otherVersion.Spec.Versions[0].Name = "v2"

	for name, crd := range map[string]*apiextensionsv1.CustomResourceDefinition{
		"tuple-form items":   tuple,
		"no schema":          noSchema,
		"no openAPIV3Schema": emptySchema,
		"version not in CRD": otherVersion,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRedactor(t, &countingCRDs{crd: crd})
			before := failures(t, r)
			got, err := r.RedactObject(ctx, widgetGVK, widgetWithSecret())
			assertDropped(t, r, before, got, err)
		})
	}
}
