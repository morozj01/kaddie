package propose

import (
	"context"
	"encoding/json"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/morozj01/kaddie/pkg/apis/v1alpha1"
	"github.com/morozj01/kaddie/pkg/tools/api"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
)

// Redactor is pkg/redact's RedactObject.
type Redactor interface {
	RedactObject(ctx context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error)
}

var proposalGVK = v1alpha1.GroupVersion.WithKind("SREProposal")

// get is get_proposal: a live GET in the proposal namespace, redacted like any
// read, without managedFields, next to its outcome.
func (d Deps) get(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	var p v1alpha1.SREProposal
	if err := d.Cluster.Get(ctx, client.ObjectKey{Namespace: d.Namespace, Name: a.Name}, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return catalog.Result{}, api.NewError(api.ReasonNotFound, "no proposal named "+a.Name)
		}
		return catalog.Result{}, err
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&p)
	if err != nil {
		return catalog.Result{}, err
	}
	raw["apiVersion"], raw["kind"] = v1alpha1.GroupVersion.String(), proposalGVK.Kind
	if md, ok := raw["metadata"].(map[string]any); ok {
		delete(md, "managedFields")
	}
	red, err := d.Redactor.RedactObject(ctx, proposalGVK, raw)
	if err != nil {
		return catalog.Result{}, err
	}
	content, err := catalog.JSON(map[string]any{"outcome": StateOf(&p, d.Expiry, d.now()), "proposal": red})
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{ContentType: contentJSON, Content: content, Attribution: namespacesOf(&p.Spec)}, nil
}
