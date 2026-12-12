// Package readable holds what every cluster-read tool shares (base §10.2,
// kaddie-tools tab §12.2): the lookup of a readable type, and the mapping of
// an API-server error to the error the model sees. A read of a kind that
// discovery doesn't call readable is refused before any API call; a 403 that
// still comes back is returned as Forbidden, counted by the server in
// kaddie_agent_reads_forbidden_total, and flips the type to type-only.
package readable

import (
	"context"
	"errors"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
)

type Types interface {
	// ResolveReadable returns an *api.Error for an unknown or ambiguous kind
	// (InvalidArguments) and for a type that isn't readable (Forbidden).
	ResolveReadable(ctx context.Context, kind string, group *string) (discovery.Type, error)
	Denied(t discovery.Type)
}

// Core is the group argument of the core API group.
func Core() *string { g := ""; return &g }

func Group(name string) *string { return &name }

// KubeError maps an API-server error to the model-facing error. The server
// redacts its text before it leaves, because it can echo what the agent sent
// and the names of objects. onForbidden runs on a 403 (it may be nil). An
// error that isn't the agent's doing comes back unchanged and becomes
// Internal. resource names the type read, for the Forbidden metric.
func KubeError(err error, resource string, onForbidden func()) error {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return err
	}
	msg := status.Status().Message
	switch {
	case apierrors.IsForbidden(err):
		if onForbidden != nil {
			onForbidden()
		}
		e := api.NewError(api.ReasonForbidden, msg)
		e.Resource = resource
		return e
	case apierrors.IsNotFound(err):
		return api.NewError(api.ReasonNotFound, msg)
	case apierrors.IsBadRequest(err), apierrors.IsInvalid(err):
		return api.NewError(api.ReasonInvalidArguments, msg)
	case apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		return api.NewError(api.ReasonTimeout, msg)
	case apierrors.IsServiceUnavailable(err):
		return api.NewError(api.ReasonSourceUnavailable, msg)
	case apierrors.IsTooManyRequests(err):
		e := api.NewError(api.ReasonRateLimited, msg)
		if secs, ok := apierrors.SuggestsClientDelay(err); ok {
			e.Details = map[string]any{"retryAfterSeconds": secs}
		}
		return e
	}
	return err
}
