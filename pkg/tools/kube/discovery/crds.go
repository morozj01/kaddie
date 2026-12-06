package discovery

import (
	"context"
	"fmt"
	"sync"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// CRDGetter reads a CustomResourceDefinition with the agent's read role.
type CRDGetter interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*apiextensionsv1.CustomResourceDefinition, error)
}

// DefaultCRDTTL is how long a CRD read, or its absence, is reused.
const DefaultCRDTTL = 10 * time.Second

type crdEntry struct {
	crd *apiextensionsv1.CustomResourceDefinition
	at  time.Time
}

// CRDs reads CustomResourceDefinitions for describe_type and, as a
// redact.CRDSource, for the schema targets of custom resources. Reads are
// reused for a short while: redaction asks once per object.
type CRDs struct {
	Client CRDGetter
	// Resource maps a group and kind to its plural resource name, which with
	// the group names the CRD. Service.ResourceOf is the usual one.
	Resource func(group, kind string) (string, bool)
	TTL      time.Duration

	mu    sync.Mutex
	cache map[string]crdEntry
}

// Get returns the CRD called name, or nil when there is none.
func (c *CRDs) Get(ctx context.Context, name string) (*apiextensionsv1.CustomResourceDefinition, error) {
	ttl := c.TTL
	if ttl <= 0 {
		ttl = DefaultCRDTTL
	}
	c.mu.Lock()
	if e, ok := c.cache[name]; ok && time.Since(e.at) < ttl {
		c.mu.Unlock()
		return e.crd, nil
	}
	c.mu.Unlock()
	crd, err := c.Client.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		crd, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.cache == nil {
		c.cache = map[string]crdEntry{}
	}
	c.cache[name] = crdEntry{crd: crd, at: time.Now()}
	c.mu.Unlock()
	return crd, nil
}

// CRD implements redact.CRDSource: nil for a kind no CRD serves. The core
// group has none. A kind discovery doesn't know can't be told from a custom
// resource, so the read fails closed.
func (c *CRDs) CRD(ctx context.Context, gk schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
	if gk.Group == "" {
		return nil, nil
	}
	resource, ok := c.Resource(gk.Group, gk.Kind)
	if !ok {
		return nil, fmt.Errorf("kind %s is not in API discovery", gk)
	}
	return c.Get(ctx, resource+"."+gk.Group)
}
