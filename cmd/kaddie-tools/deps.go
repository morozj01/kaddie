package main

import (
	"context"
	"crypto/tls"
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
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/morozj01/kaddie/pkg/apis/v1alpha1"
	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/killswitch"
	"github.com/morozj01/kaddie/pkg/redact"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
	"github.com/morozj01/kaddie/pkg/tools/kube/discovery"
	"github.com/morozj01/kaddie/pkg/tools/kube/objects"
	"github.com/morozj01/kaddie/pkg/tools/kube/proposals"
	"github.com/morozj01/kaddie/pkg/tools/server"
)

const (
	// kubeQPS and kubeBurst lift client-go's defaults: discovery runs one
	// access review per type, and the reads of concurrent runs share the client.
	kubeQPS   = 50
	kubeBurst = 100

	redactTimeout   = 2 * time.Second
	tokenReviewTTL  = 60 * time.Second
	shutdownTimeout = 10 * time.Second
	readHeaderLimit = 10 * time.Second
)

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// readiness is what /readyz reports (§4.3): the SREConfig read, the first
// discovery snapshot, the proposal cache and the TLS pair. The redaction key
// is checked at startup, before anything is built.
type readiness struct {
	mode      atomic.Bool
	proposals atomic.Bool
	discovery func() bool
	certs     *certFiles
}

func (r *readiness) check() error {
	switch {
	case !r.mode.Load():
		return errors.New("the SREConfig has not been read yet")
	case !r.proposals.Load():
		return errors.New("the SREProposal cache has not synced")
	case !r.discovery():
		return errors.New("the first API discovery snapshot is not built")
	}
	if _, err := r.certs.get(nil); err != nil {
		return errors.New("the TLS key pair is not readable")
	}
	return nil
}

func serve(ctx context.Context, st *settings, f flags, key []byte, certs *certFiles, log *slog.Logger) error {
	restCfg, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("in-cluster kube config: %w", err)
	}
	restCfg.QPS, restCfg.Burst = kubeQPS, kubeBurst
	kube, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return fmt.Errorf("kube client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return fmt.Errorf("dynamic client: %w", err)
	}
	meta, err := metadata.NewForConfig(restCfg)
	if err != nil {
		return fmt.Errorf("metadata client: %w", err)
	}
	ext, err := apiextensionsclient.NewForConfig(restCfg)
	if err != nil {
		return fmt.Errorf("apiextensions client: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	control, err := client.NewWithWatch(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("SREConfig client: %w", err)
	}

	var svc *discovery.Service
	crds := &discovery.CRDs{
		Client:   ext.ApiextensionsV1().CustomResourceDefinitions(),
		Resource: func(group, kind string) (string, bool) { return svc.ResourceOf(group, kind) },
	}
	red, err := redact.New(redact.Config{Key: key, CRDs: crds, Timeout: redactTimeout})
	if err != nil {
		return err
	}
	pcache, pstore, err := proposals.Setup(ctx, restCfg, scheme, f.namespace, red)
	if err != nil {
		return err
	}
	svc = discovery.New(discovery.Config{
		Discovery: kube.Discovery(),
		Reviewer:  discovery.KubeReviewer{Client: kube},
		Proposals: pstore,
		Log:       log,
	})

	builtins := discovery.Tools(discovery.Deps{
		Service: svc,
		Schemas: discovery.KubeSchemas{CRDs: crds, OpenAPI: func() openapi.Client { return kube.Discovery().OpenAPIV3() }},
		Text:    red,
	})
	builtins = append(builtins, objects.Tools(objects.Deps{Dynamic: dyn, Types: svc, Redactor: red})...)
	cat, err := catalog.New(builtins, nil)
	if err != nil {
		return fmt.Errorf("catalog: %w", err)
	}

	modeGauge := killswitch.NewModeGauge()
	sw := killswitch.New(killswitch.Config{Client: control, Mode: modeGauge, Logger: log})
	ready := &readiness{discovery: svc.Ready, certs: certs}
	metrics := server.NewMetrics()
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	reg.MustRegister(red.Collectors()...)
	reg.MustRegister(modeGauge)
	if err := metrics.Register(reg); err != nil {
		return err
	}

	srv := server.New(server.Config{
		Authn: authn.NewAuthenticator(authn.AuthenticatorConfig{
			Reviewer: authn.NewKubeTokenReviewer(kube), Audience: authn.ToolsAudience, TTL: tokenReviewTTL, Log: log,
		}),
		Catalog: catalog.NewStore(cat), Mode: sw, Redactor: red, Proposals: pstore,
		Limits:  server.Limits{MaxResultBytes: st.MaxResultBytes, MaxArgumentBytes: st.MaxArgumentBytes, Timeout: st.Timeout},
		Metrics: metrics, Log: log, Ready: ready.check,
	})

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 3)
	go sw.Watch(ctx)
	go svc.Run(ctx)
	go func() { errc <- pcache.Start(ctx) }()
	go confirmModeRead(ctx, sw, &ready.mode)
	go func() {
		if pcache.WaitForCacheSync(ctx) {
			ready.proposals.Store(true)
		}
	}()
	if err := proposals.OnReadProposalChange(ctx, pcache, svc.Trigger); err != nil {
		return fmt.Errorf("proposal watch: %w", err)
	}
	crdInformer := metadatainformer.NewFilteredMetadataInformer(meta, crdGVR, "", 0, cache.Indexers{}, nil)
	if _, err := crdInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { svc.Trigger() },
		UpdateFunc: func(_, _ any) { svc.Trigger() },
		DeleteFunc: func(any) { svc.Trigger() },
	}); err != nil {
		return fmt.Errorf("CRD watch: %w", err)
	}
	go crdInformer.Informer().Run(ctx.Done())

	api := &http.Server{
		Addr: f.apiAddr, Handler: srv.Handler(), ReadHeaderTimeout: readHeaderLimit,
		TLSConfig: &tls.Config{GetCertificate: certs.get, MinVersion: tls.VersionTLS12},
	}
	health := &http.Server{Addr: f.healthAddr, Handler: srv.Health(), ReadHeaderTimeout: readHeaderLimit}
	metricsSrv := &http.Server{Addr: f.metricsAddr, Handler: server.MetricsHandler(reg), ReadHeaderTimeout: readHeaderLimit}
	go func() { errc <- api.ListenAndServeTLS("", "") }()
	go func() { errc <- health.ListenAndServe() }()
	go func() { errc <- metricsSrv.ListenAndServe() }()
	log.Info("kaddie-tools serving", "api", f.apiAddr, "health", f.healthAddr, "metrics", f.metricsAddr, "catalog", cat.Hash())

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
		cancel()
	}
	down, stop := context.WithTimeout(context.Background(), shutdownTimeout)
	defer stop()
	for _, s := range []*http.Server{api, health, metricsSrv} {
		_ = s.Shutdown(down)
	}
	if errors.Is(runErr, http.ErrServerClosed) {
		runErr = nil
	}
	return runErr
}

// confirmModeRead sets ok once a read of SREConfig/default has succeeded.
func confirmModeRead(ctx context.Context, sw *killswitch.Switch, ok *atomic.Bool) {
	for ctx.Err() == nil {
		if _, err := sw.Mode(ctx); err == nil {
			ok.Store(true)
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
