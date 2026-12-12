package proposal

import "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"

// AddressViolations returns one line per piece of req's address (apiVersion,
// resource, subresource, namespace, name) that is not a single valid URL path
// segment. An executor must not send a request with any violation.
func AddressViolations(req v1alpha1.RequestFields) []string {
	_, bad := addressOf(req)
	return bad
}
