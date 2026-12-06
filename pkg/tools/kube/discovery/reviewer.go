package discovery

import (
	"context"

	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Reviewer says whether kaddie-tools' own identity may list a resource across
// the cluster. A rule that lands in the read role makes this true; removing it
// makes it false again.
type Reviewer interface {
	CanList(ctx context.Context, group, resource string) (bool, error)
}

// KubeReviewer asks the API server with SelfSubjectAccessReview.
type KubeReviewer struct{ Client kubernetes.Interface }

func (k KubeReviewer) CanList(ctx context.Context, group, resource string) (bool, error) {
	r, err := k.Client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authzv1.SelfSubjectAccessReview{
		Spec: authzv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authzv1.ResourceAttributes{
			Verb: "list", Group: group, Resource: resource,
		}},
	}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	return r.Status.Allowed, nil
}
