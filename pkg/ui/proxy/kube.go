package proxy

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/ui/authn"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

const (
	kubePrefix  = "/api/k8s"
	maxKubeBody = 2 << 20
)

var kubeHeaders = []string{"Accept", "Accept-Encoding", "Content-Type", "If-Match", "If-None-Match"}

var metricResources = map[string]bool{
	"namespaces": true, "nodes": true, "pods": true, "services": true, "endpoints": true, "events": true,
	"configmaps": true, "persistentvolumeclaims": true, "persistentvolumes": true, "serviceaccounts": true,
	"deployments": true, "replicasets": true, "statefulsets": true, "daemonsets": true, "jobs": true, "cronjobs": true,
	"ingresses": true, "networkpolicies": true, "horizontalpodautoscalers": true, "poddisruptionbudgets": true,
	"storageclasses": true, "roles": true, "rolebindings": true, "clusterroles": true, "clusterrolebindings": true,
	"sreconfigs": true, "sretriggers": true, "sreproposals": true,
	"selfsubjectaccessreviews": true, "selfsubjectrulesreviews": true,
}

func (p *Proxy) handleKube(w http.ResponseWriter, r *http.Request) {
	d := Classify(Request{
		Method: r.Method,
		Path:   strings.TrimPrefix(r.URL.EscapedPath(), kubePrefix),
		Query:  r.URL.Query(),
		Header: r.Header,
	})
	if !d.Allowed {
		p.d.Log.Warn("kube proxy refused a request", "reason", server.CodeNotAllowed, "refusal", d.Rule, "method", r.Method)
		server.WriteError(w, r, http.StatusForbidden, server.CodeNotAllowed, "not allowed through the kube proxy: "+d.Message)
		return
	}
	token, ok := authn.BearerToken(r)
	if !ok {
		server.WriteError(w, r, http.StatusUnauthorized, server.CodeUnauthenticated, "send the kube token as one Authorization: Bearer header; sign in again")
		return
	}
	if r.ContentLength > maxKubeBody {
		server.WriteError(w, r, http.StatusRequestEntityTooLarge, server.CodeBadRequest, "the request body is larger than the kube proxy forwards")
		return
	}
	server.Annotate(r).Upstream = "kube"
	if r.Body != nil && r.ContentLength != 0 {
		r.Body = http.MaxBytesReader(w, r.Body, maxKubeBody)
	}
	(&httputil.ReverseProxy{
		Rewrite:   func(pr *httputil.ProxyRequest) { p.rewriteKube(pr, d.Target, token) },
		Transport: p.d.KubeTransport,
		ModifyResponse: func(resp *http.Response) error {
			dropHopByHop(resp.Header)
			if resp.StatusCode == http.StatusForbidden {
				p.d.Metrics.RBACDenied.WithLabelValues(rbacLabel(d.Target)).Inc()
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if clientGone(err) {
				return
			}
			p.d.Log.Warn("kube-apiserver request failed", "reason", server.CodeUpstreamError, "cause", upstream.FailureCause(err))
			server.WriteError(w, r, http.StatusBadGateway, server.CodeUpstreamError, "the kube-apiserver could not be reached")
		},
	}).ServeHTTP(w, r)
}

func (p *Proxy) rewriteKube(pr *httputil.ProxyRequest, t Target, token string) {
	out := pr.Out
	out.URL.Scheme, out.URL.Host = p.kube.Scheme, p.kube.Host
	out.URL.Path = "/" + strings.Join(t.Segments, "/")
	out.URL.RawPath = "/" + escapeSegments(t.Segments)
	out.URL.RawQuery = pr.In.URL.RawQuery
	out.Host = ""
	out.Header = http.Header{}
	copyHeaders(out.Header, pr.In.Header, kubeHeaders...)
	out.Header.Set("Authorization", "Bearer "+token)
	out.Header.Set("User-Agent", "kaddie-ui/"+p.d.Version)
}

func escapeSegments(segs []string) string {
	esc := make([]string, len(segs))
	for i, s := range segs {
		esc[i] = url.PathEscape(s)
	}
	return strings.Join(esc, "/")
}

func rbacLabel(t Target) string {
	if metricResources[t.Resource] {
		return t.Resource
	}
	return "other"
}
