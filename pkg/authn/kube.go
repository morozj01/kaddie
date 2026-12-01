package authn

import (
	"context"

	authenticationv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type kubeTokenReviewer struct{ c kubernetes.Interface }

// NewKubeTokenReviewer reviews tokens with the TokenReview API.
func NewKubeTokenReviewer(c kubernetes.Interface) TokenReviewer { return kubeTokenReviewer{c} }

func (k kubeTokenReviewer) Review(ctx context.Context, token string, audiences []string) (TokenStatus, error) {
	tr, err := k.c.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{Token: token, Audiences: audiences},
	}, metav1.CreateOptions{})
	if err != nil {
		return TokenStatus{}, err
	}
	return TokenStatus{Authenticated: tr.Status.Authenticated, Username: tr.Status.User.Username, Audiences: tr.Status.Audiences}, nil
}

type kubeAccessReviewer struct{ c kubernetes.Interface }

// NewKubeAccessReviewer reviews access with the SubjectAccessReview API.
func NewKubeAccessReviewer(c kubernetes.Interface) AccessReviewer { return kubeAccessReviewer{c} }

func (k kubeAccessReviewer) Review(ctx context.Context, spec authzv1.SubjectAccessReviewSpec) (bool, error) {
	sar, err := k.c.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authzv1.SubjectAccessReview{Spec: spec}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	return sar.Status.Allowed, nil
}
