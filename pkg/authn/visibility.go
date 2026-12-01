package authn

import (
	"context"
	"slices"

	authzv1 "k8s.io/api/authorization/v1"
)

// Visible runs harness §5.5's transcript visibility check for the session
// sessionID: get on pods/log in every namespace of the session, plus
// cluster-wide when clusterWide. All must allow. A session with no namespaces
// and clusterWide false needs nothing here.
func (z *Authorizer) Visible(ctx context.Context, id Identity, sessionID string, namespaces []string, clusterWide bool) error {
	checks := make([]string, 0, len(namespaces)+1)
	if clusterWide {
		checks = append(checks, "")
	}
	checks = append(checks, slices.Compact(slices.Sorted(slices.Values(namespaces)))...)
	for _, ns := range checks {
		allowed, err := z.review(ctx, id, authzv1.ResourceAttributes{Verb: "get", Resource: "pods", Subresource: "log", Namespace: ns})
		if err != nil {
			return err
		}
		if !allowed {
			e := reject(ErrVisibilityDenied, "pods_log_denied")
			z.cfg.Metrics.Count(MethodSAR, OutcomeRejected)
			z.cfg.Metrics.VisibilityDenied.Inc()
			z.audit.denied("pods_log_denied", e, "actor", "human:"+id.Username, "sessionId", sessionID, "namespace", ns, "clusterWide", ns == "" && clusterWide)
			return e
		}
	}
	z.cfg.Metrics.Count(MethodSAR, OutcomeOK)
	return nil
}
