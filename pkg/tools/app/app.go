// Package app assembles kaddie-tools from its parts: the clients of the
// cluster, the redactor, discovery, the built-in tools, the kill switch and the
// server. cmd/kaddie-tools adds the listeners and the certificate; the
// envtest suite runs the same assembly against a real API server.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/metadata/metadatainformer"
	"k8s.io/client-go/openapi"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/morozj01/kaddie/pkg/apis/v1alpha1"
	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/killswitch"
	proposalschema "github.com/morozj01/kaddie/pkg/proposal/schema"
	"github.com/morozj01/kaddie/pkg/redact"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
	"github.com/morozj01/kaddie/pkg/tools/kube/discovery"
	"github.com/morozj01/kaddie/pkg/tools/kube/events"
	"github.com/morozj01/kaddie/pkg/tools/kube/logs"
	kubemetrics "github.com/morozj01/kaddie/pkg/tools/kube/metrics"
	"github.com/morozj01/kaddie/pkg/tools/kube/objects"
	"github.com/morozj01/kaddie/pkg/tools/kube/proposals"
	"github.com/morozj01/kaddie/pkg/tools/kube/protections"
	"github.com/morozj01/kaddie/pkg/tools/kube/topology"
	"github.com/morozj01/kaddie/pkg/tools/propose"
	"github.com/morozj01/kaddie/pkg/tools/server"
)

const (
	// KubeQPS and KubeBurst lift client-go's defaults: discovery runs one
	// access review per type, and the reads of concurrent runs share the client.
	KubeQPS   = 50
	KubeBurst = 100

	redactTimeout  = 2 * time.Second
	tokenReviewTTL = 60 * time.Second
)

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// Config is what New needs.
type Config struct {
	// Rest is kaddie-tools' own identity. New raises its QPS and burst.
	Rest *rest.Config
	// Key is the redaction HMAC key.
	Key []byte
	// Namespace holds the SREProposals the harness reads.
	Namespace string
	Limits    server.Limits
	Log       *slog.Logger
	// ExtraReady adds a check to /readyz, such as the TLS pair being readable.
	ExtraReady func() error
	// DiscoveryInterval defaults to discovery.DefaultInterval.
	DiscoveryInterval time.Duration
	// ModeMaxAge defaults to killswitch.DefaultMaxAge.
	ModeMaxAge time.Duration
	// ProposalExpiry is proposals.expirySeconds; zero means proposals never expire.
	ProposalExpiry time.Duration
}

// App is an assembled kaddie-tools.
type App struct {
	// Server serves the API, /healthz and /readyz.
	Server *server.Server
	// Registry holds every metric of the process.
	Registry *prometheus.Registry
	// Discovery is the type snapshot behind the tools.
	Discovery *discovery.Service
	// CatalogHash is the catalog this replica serves.
	CatalogHash string

	log     *slog.Logger
	meta    metadata.Interface
	pcache  crcache.Cache
	pstore  *proposals.Store
	sw      *killswitch.Switch
	modeOK  atomic.Bool
	cacheOK atomic.Bool
}

// New builds the parts. Nothing runs until Run.
func New(cfg Config) (*App, error) {
	rc := rest.CopyConfig(cfg.Rest)
	rc.QPS, rc.Burst = KubeQPS, KubeBurst
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("kube client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("dynamic client: %w", err)
	}
	meta, err := metadata.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("metadata client: %w", err)
	}
	ext, err := apiextensionsclient.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("apiextensions client: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	control, err := client.NewWithWatch(rc, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("SREConfig client: %w", err)
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}

	a := &App{log: log, meta: meta}
	var svc *discovery.Service
	crds := &discovery.CRDs{
		Client:   ext.ApiextensionsV1().CustomResourceDefinitions(),
		Resource: func(group, kind string) (string, bool) { return svc.ResourceOf(group, kind) },
	}
	red, err := redact.New(redact.Config{Key: cfg.Key, CRDs: crds, Timeout: redactTimeout})
	if err != nil {
		return nil, err
	}
	a.pcache, a.pstore, err = proposals.Setup(context.Background(), rc, scheme, cfg.Namespace, red)
	if err != nil {
		return nil, err
	}
	svc = discovery.New(discovery.Config{
		Discovery: kube.Discovery(),
		Reviewer:  discovery.KubeReviewer{Client: kube},
		Proposals: a.pstore,
		Interval:  cfg.DiscoveryInterval,
		Log:       log,
	})
	a.Discovery = svc

	builtins := discovery.Tools(discovery.Deps{
		Service: svc,
		Schemas: discovery.KubeSchemas{CRDs: crds, OpenAPI: func() openapi.Client { return kube.Discovery().OpenAPIV3() }},
		Text:    red,
	})
	builtins = append(builtins, objects.Tools(objects.Deps{Dynamic: dyn, Types: svc, Redactor: red})...)
	builtins = append(builtins, events.Tools(events.Deps{Events: events.KubeLister{Client: kube}, Types: svc, Redactor: red})...)
	builtins = append(builtins, logs.Tools(logs.Deps{Source: logs.KubeSource{Client: kube}, Types: svc, Redactor: red, MaxResultBytes: cfg.Limits.MaxResultBytes})...)
	builtins = append(builtins, topology.Tools(topology.Deps{Dynamic: dyn, Types: svc, Redactor: red})...)
	builtins = append(builtins, kubemetrics.Tools(kubemetrics.Deps{Dynamic: dyn, Types: svc, Redactor: red})...)
	builtins = append(builtins, protections.Tools()...)
	builtins = append(builtins, propose.Tools(propose.Deps{
		Cluster: control, Namespace: cfg.Namespace, Redactor: red, Schemas: proposalschema.Vendored(), Expiry: cfg.ProposalExpiry,
	})...)
	cat, err := catalog.New(builtins, nil)
	if err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	a.CatalogHash = cat.Hash()

	modeGauge := killswitch.NewModeGauge()
	a.sw = killswitch.New(killswitch.Config{Client: control, Mode: modeGauge, MaxAge: cfg.ModeMaxAge, Logger: log})
	metrics := server.NewMetrics()
	a.Registry = prometheus.NewRegistry()
	a.Registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	a.Registry.MustRegister(red.Collectors()...)
	a.Registry.MustRegister(modeGauge)
	if err := metrics.Register(a.Registry); err != nil {
		return nil, err
	}

	a.Server = server.New(server.Config{
		Authn: authn.NewAuthenticator(authn.AuthenticatorConfig{
			Reviewer: authn.NewKubeTokenReviewer(kube), Audience: authn.ToolsAudience, TTL: tokenReviewTTL, Log: log,
		}),
		Catalog: catalog.NewStore(cat), Mode: a.sw, Redactor: red, Proposals: a.pstore,
		Limits: cfg.Limits, Metrics: metrics, Log: log,
		Ready: func() error { return a.ready(cfg.ExtraReady) },
	})
	return a, nil
}

// MetricsHandler serves /metrics.
func (a *App) MetricsHandler() http.Handler { return server.MetricsHandler(a.Registry) }

// ready is /readyz (§4.3): the SREConfig read, the proposal cache and the first
// discovery snapshot, plus extra. The redaction key is checked before New.
func (a *App) ready(extra func() error) error {
	switch {
	case !a.modeOK.Load():
		return errors.New("the SREConfig has not been read yet")
	case !a.cacheOK.Load():
		return errors.New("the SREProposal cache has not synced")
	case !a.Discovery.Ready():
		return errors.New("the first API discovery snapshot is not built")
	}
	if extra != nil {
		return extra()
	}
	return nil
}

// Run starts the watches and loops and returns when ctx ends, or when the
// proposal cache stops.
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 1)
	go a.sw.Watch(ctx)
	go a.Discovery.Run(ctx)
	go func() { errc <- a.pcache.Start(ctx) }()
	go a.confirmModeRead(ctx)
	go func() {
		if a.pcache.WaitForCacheSync(ctx) {
			a.cacheOK.Store(true)
			if err := proposals.OnReadProposalChange(ctx, a.pcache, a.Discovery.Trigger); err != nil && ctx.Err() == nil {
				a.log.Error("proposal watch", "error", err.Error())
			}
		}
	}()
	crds := metadatainformer.NewFilteredMetadataInformer(a.meta, crdGVR, "", 0, cache.Indexers{}, nil)
	if _, err := crds.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { a.Discovery.Trigger() },
		UpdateFunc: func(_, _ any) { a.Discovery.Trigger() },
		DeleteFunc: func(any) { a.Discovery.Trigger() },
	}); err != nil {
		return fmt.Errorf("CRD watch: %w", err)
	}
	go crds.Informer().Run(ctx.Done())
	select {
	case <-ctx.Done():
		return nil
	case err := <-errc:
		return err
	}
}

// confirmModeRead sets modeOK once a read of SREConfig/default has succeeded.
func (a *App) confirmModeRead(ctx context.Context) {
	for ctx.Err() == nil {
		if _, err := a.sw.Mode(ctx); err == nil {
			a.modeOK.Store(true)
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
