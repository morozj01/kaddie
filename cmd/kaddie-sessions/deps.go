package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
	"github.com/kaddieorg/kaddie/pkg/sessionstore/grpcstore"
)

func buildDeps(ctx context.Context, st *settings, log *slog.Logger) (server.Deps, func(), error) {
	restCfg, err := rest.InClusterConfig()
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("in-cluster kube config: %w", err)
	}
	kube, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("kube client: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return server.Deps{}, nil, err
	}
	control, err := client.NewWithWatch(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("SREConfig client: %w", err)
	}

	certs, err := newCertFiles(tlsDir)
	if err != nil {
		return server.Deps{}, nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	store, err := grpcstore.Dial(dialCtx, st.StoreSocket)
	if err != nil {
		return server.Deps{}, nil, fmt.Errorf("store driver on %s: %w", st.StoreSocket, err)
	}
	apiL, err := listen(st.APIPort)
	if err != nil {
		_ = store.Close()
		return server.Deps{}, nil, err
	}
	probeL, err := listen(probePort)
	if err != nil {
		_ = store.Close()
		_ = apiL.Close()
		return server.Deps{}, nil, err
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return server.Deps{
		Store: store, Kube: kube, Control: control,
		TokenReviewer: authn.NewKubeTokenReviewer(kube), AccessReviewer: authn.NewKubeAccessReviewer(kube),
		Registry: reg,
		API:      apiL, TLS: &tls.Config{GetCertificate: certs.get, MinVersion: tls.VersionTLS12},
		Probe: probeL, Log: log,
	}, func() { _ = store.Close() }, nil
}

type certFiles struct {
	crt, key string

	mu   sync.Mutex
	cert *tls.Certificate
	mod  time.Time
}

func newCertFiles(dir string) (*certFiles, error) {
	c := &certFiles{crt: filepath.Join(dir, "tls.crt"), key: filepath.Join(dir, "tls.key")}
	if _, err := c.get(nil); err != nil {
		return nil, fmt.Errorf("TLS key pair in %s: %w", dir, err)
	}
	return c, nil
}

func (c *certFiles) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fi, err := os.Stat(c.crt)
	if err != nil {
		if c.cert != nil {
			return c.cert, nil
		}
		return nil, err
	}
	if c.cert != nil && fi.ModTime().Equal(c.mod) {
		return c.cert, nil
	}
	pair, err := tls.LoadX509KeyPair(c.crt, c.key)
	if err != nil {
		if c.cert != nil {
			return c.cert, nil
		}
		return nil, err
	}
	c.cert, c.mod = &pair, fi.ModTime()
	return c.cert, nil
}
