package redact_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/redact"
)

var (
	widgetGVK = schema.GroupVersionKind{Group: "widgets.example.com", Version: "v1", Kind: "Widget"}
	secretGVK = schema.GroupVersionKind{Version: "v1", Kind: "Secret"}
)

func widgetWithSecret() map[string]any {
	return map[string]any{
		"apiVersion": "widgets.example.com/v1",
		"kind":       "Widget",
		"metadata":   map[string]any{"name": "w"},
		"spec":       map[string]any{"password": "planted-secret-value"},
	}
}

// assertDropped checks the whole payload was dropped: RedactionFailed, no
// object, one more failure counted, and nothing of the payload in the error.
func assertDropped(t *testing.T, r *redact.Redactor, before float64, got map[string]any, err error) {
	t.Helper()
	if !errors.Is(err, redact.ErrRedactionFailed) {
		t.Fatalf("err = %v, want ErrRedactionFailed", err)
	}
	if got != nil {
		t.Errorf("a payload came back with the failure: %v", got)
	}
	if n := failures(t, r); n != before+1 {
		t.Errorf("kaddie_tools_redaction_failures_total = %v, want %v", n, before+1)
	}
	if strings.Contains(err.Error(), "planted-secret-value") {
		t.Errorf("the error carries payload text: %v", err)
	}
}

func TestT33_PanicDropsThePayload(t *testing.T) {
	r := newRedactor(t, crdFunc(func(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
		panic("boom planted-secret-value")
	}))
	before := failures(t, r)
	got, err := r.RedactObject(ctx, widgetGVK, widgetWithSecret())
	assertDropped(t, r, before, got, err)
	if strings.Contains(err.Error(), "boom") {
		t.Errorf("the error carries the panic value: %v", err)
	}
}

func TestT33_TimeoutDropsThePayload(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	r := newRedactorWith(t, redact.Config{
		Key:     testKey,
		Timeout: shortTimeout,
		CRDs: crdFunc(func(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
			<-release
			return nil, nil
		}),
	})
	before := failures(t, r)
	start := time.Now()
	got, err := r.RedactObject(ctx, widgetGVK, widgetWithSecret())
	assertDropped(t, r, before, got, err)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the timeout took %v", elapsed)
	}
}

func TestT33_CallerCancellationDropsThePayload(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	r := newRedactor(t, crdFunc(func(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
		<-release
		return nil, nil
	}))
	cancelled, cancel := context.WithCancel(ctx)
	time.AfterFunc(shortTimeout, cancel)
	before := failures(t, r)
	got, err := r.RedactObject(cancelled, widgetGVK, widgetWithSecret())
	assertDropped(t, r, before, got, err)
}

func TestT33_UnreadableCRDDropsThePayload(t *testing.T) {
	r := newRedactor(t, crdFunc(func(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
		return nil, errors.New("forbidden: planted-secret-value")
	}))
	before := failures(t, r)
	got, err := r.RedactObject(ctx, widgetGVK, widgetWithSecret())
	assertDropped(t, r, before, got, err)
}

func TestT33_ValueTheRedactorCannotCopyDropsThePayload(t *testing.T) {
	r := newRedactor(t, noCRDs)
	obj := map[string]any{"kind": "Secret", "spec": map[string]any{"replicas": 3}} // int is not a JSON value
	before := failures(t, r)
	got, err := r.RedactObject(ctx, secretGVK, obj)
	assertDropped(t, r, before, got, err)
}

func TestT33_ARedactorKeepsWorkingAfterAFailure(t *testing.T) {
	calls := 0
	r := newRedactor(t, crdFunc(func(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
		calls++
		if calls == 1 {
			panic("first call")
		}
		return nil, nil
	}))
	if _, err := r.RedactObject(ctx, secretGVK, map[string]any{"kind": "Secret"}); !errors.Is(err, redact.ErrRedactionFailed) {
		t.Fatalf("err = %v", err)
	}
	out, err := r.RedactObject(ctx, secretGVK, map[string]any{"kind": "Secret", "data": map[string]any{"k": "dmFsdWU="}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(toJSON(t, out), "dmFsdWU=") {
		t.Errorf("secret value survived: %v", out)
	}
	if n := failures(t, r); n != 1 {
		t.Errorf("failures = %v, want 1", n)
	}
}

// T33: a kind without a profile is never refused for that reason.
func TestT33_KindWithoutAProfileIsNotRefused(t *testing.T) {
	r := newRedactor(t, noCRDs)
	gvk := schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Gizmo"}
	out, err := r.RedactObject(ctx, gvk, map[string]any{
		"kind": "Gizmo",
		"spec": map[string]any{"password": "planted-secret-value", "replicas": int64(2)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out == nil || strings.Contains(toJSON(t, out), "planted-secret-value") {
		t.Errorf("got %v", out)
	}
	if n := failures(t, r); n != 0 {
		t.Errorf("failures = %v, want 0", n)
	}
}
