// Package redact is the redaction of native cluster reads (base §10.3): the
// one deterministic step that strips credentials from the objects, pod logs,
// events and API errors kaddie-tools returns to the agent. Only kaddie-tools
// imports it. Nothing at install time changes what it redacts except the HMAC
// key, and every failure drops the payload (fail closed).
package redact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ErrRedactionFailed is the reason every failed redaction carries. kaddie-tools
// returns it to the agent as RedactionFailed with nothing from the read.
var ErrRedactionFailed = errors.New("RedactionFailed")

// stage names where a redaction failed. A failure's text is only its stage,
// never a cause's message, which could quote the payload.
type stage string

const (
	stagePanic     stage = "panic"
	stageTimeout   stage = "timeout"
	stageCopy      stage = "copy"
	stageCRDRead   stage = "crd-read"
	stageCRDSchema stage = "crd-schema"
	stageParse     stage = "parse"
)

func fail(s stage) error { return fmt.Errorf("%w: %s", ErrRedactionFailed, s) }

// DefaultTimeout bounds one redaction when Config.Timeout is zero.
const DefaultTimeout = 5 * time.Second

// MinKeyBytes is the shortest HMAC key LoadKey accepts.
const MinKeyBytes = 32

// CRDSource finds the CustomResourceDefinition that serves a kind, read with
// the agent's read role.
type CRDSource interface {
	// CRD returns the CRD serving gk, or nil and no error when no CRD serves
	// it (a built-in or aggregated kind). Any other failure is an error, and
	// the read fails closed.
	CRD(ctx context.Context, gk schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error)
}

// Config configures a Redactor.
type Config struct {
	// Key is the per-install HMAC key (Secret kaddie-redaction-key).
	Key []byte
	// CRDs supplies the schema targets for custom resources.
	CRDs CRDSource
	// Timeout bounds each RedactObject and RedactText call. Zero means
	// DefaultTimeout.
	Timeout time.Duration
}

// Redactor redacts cluster reads. It is safe for concurrent use.
type Redactor struct {
	key     []byte
	crds    CRDSource
	timeout time.Duration
	targets targetCache

	redactions *prometheus.CounterVec
	failures   prometheus.Counter
}

// New returns a Redactor. It refuses an empty key and a nil CRDSource.
func New(cfg Config) (*Redactor, error) {
	if len(cfg.Key) == 0 {
		return nil, errors.New("redact: empty HMAC key")
	}
	if cfg.CRDs == nil {
		return nil, errors.New("redact: no CRD source")
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	return &Redactor{
		key:     append([]byte(nil), cfg.Key...),
		crds:    cfg.CRDs,
		timeout: timeout,
		targets: targetCache{entries: map[schema.GroupVersionKind]targetEntry{}},
		redactions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_tools_redactions_total",
			Help: "Values and spans redacted from cluster reads, by class.",
		}, []string{"class"}),
		failures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kaddie_tools_redaction_failures_total",
			Help: "Redactions that failed and dropped their payload.",
		}),
	}, nil
}

// Collectors returns the Redactor's metrics for kaddie-tools to register.
func (r *Redactor) Collectors() []prometheus.Collector {
	return []prometheus.Collector{r.redactions, r.failures}
}

// LoadKey reads the HMAC key from the mounted Secret file. The key is the
// file's content with surrounding whitespace trimmed; a missing, unreadable
// or short key is an error, so kaddie-tools refuses to start without one.
func LoadKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the path is the operator's mount, not request input.
	if err != nil {
		return nil, fmt.Errorf("redact: reading HMAC key: %w", err)
	}
	key := []byte(strings.TrimSpace(string(b)))
	if len(key) < MinKeyBytes {
		return nil, fmt.Errorf("redact: HMAC key in %s has %d bytes, need at least %d", path, len(key), MinKeyBytes)
	}
	return key, nil
}

// RedactObject returns a redacted copy of obj, a JSON-shaped object as the
// dynamic client returns it, served as gvk. obj is never modified. Any error,
// panic or timeout returns ErrRedactionFailed and no object.
func (r *Redactor) RedactObject(ctx context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error) {
	return guarded(ctx, r, func(ctx context.Context, s *run) (map[string]any, error) {
		return r.redactObject(ctx, s, gvk, obj)
	})
}

// RedactText redacts pod log text, event messages and API error messages:
// the signatures only, each match replaced in place. Pass a whole log chunk,
// not one line at a time, so a PEM block spanning lines is caught whole.
func (r *Redactor) RedactText(ctx context.Context, text string) (string, error) {
	return guarded(ctx, r, func(_ context.Context, s *run) (string, error) {
		return s.signatures(text), nil
	})
}

// guarded runs fn on its own goroutine under the Redactor's timeout. A panic,
// an error or the deadline all count one failure and return
// ErrRedactionFailed with the zero value; on success the run's tag counts go
// to kaddie_tools_redactions_total.
func guarded[T any](ctx context.Context, r *Redactor, fn func(context.Context, *run) (T, error)) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	type result struct {
		v   T
		s   *run
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{err: fail(stagePanic)}
			}
		}()
		s := r.newRun()
		v, err := fn(ctx, s)
		done <- result{v: v, s: s, err: err}
	}()

	select {
	case res := <-done:
		if res.err != nil {
			r.failures.Inc()
			return zero, res.err
		}
		for class, n := range res.s.counts {
			r.redactions.WithLabelValues(string(class)).Add(float64(n))
		}
		return res.v, nil
	case <-ctx.Done():
		r.failures.Inc()
		return zero, fail(stageTimeout)
	}
}

// targetCache holds schema targets per GroupVersionKind, valid while the
// CRD's resourceVersion is unchanged.
type targetCache struct {
	mu      sync.Mutex
	entries map[schema.GroupVersionKind]targetEntry
}

type targetEntry struct {
	resourceVersion string
	targets         []target
}
