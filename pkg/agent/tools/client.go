// Package tools is the agent's client of kaddie-tools (kaddie-tools tab §13).
// It is the only way kaddie-agent reaches the cluster: every read and every
// proposal is an HTTPS call to the broker, which redacts and attributes it.
package tools

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/morozj01/kaddie/pkg/tools/api"
)

const (
	defaultTimeout = 30 * time.Second
	// maxResponseBytes bounds what the client reads. A result is at most
	// maxResultBytes of content (64 KiB by default) plus JSON escaping; the
	// catalog and a proposal list are far smaller than this.
	maxResponseBytes = 4 << 20
	// retryPause is the wait before the one retry. A RateLimited error that
	// names retryAfterSeconds waits that long instead, up to maxRetryWait.
	retryPause   = 200 * time.Millisecond
	maxRetryWait = 2 * time.Second
)

// Config configures a Client.
type Config struct {
	// Endpoint is the base URL of kaddie-tools, such as
	// https://kaddie-tools.kaddie-system.svc:8443. Plain http is accepted for
	// a loopback address only.
	Endpoint string
	// TokenFile holds the projected ServiceAccount token (audience
	// kaddie-tools). It is read again on every request, because the kubelet
	// rotates it.
	TokenFile string
	// CAFile is the PEM bundle that signs kaddie-tools' certificate. Empty
	// means the system roots.
	CAFile string
	// Timeout bounds one HTTP request. Zero means 30 s.
	Timeout time.Duration
}

// Client calls kaddie-tools. It is safe for concurrent use.
type Client struct {
	base      string
	tokenFile string
	// http reuses connections. fresh does not: the one retry goes out on a new
	// connection, so the Service can send it to another replica.
	http  *http.Client
	fresh *http.Client
}

// New returns a Client. It reads the CA bundle now and refuses a bundle
// without a certificate.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("tools client: endpoint %q is not a base URL such as https://kaddie-tools.kaddie-system.svc:8443", cfg.Endpoint)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && loopback(u.Hostname()):
	default:
		return nil, fmt.Errorf("tools client: endpoint %q must be https: the token travels with every request", cfg.Endpoint)
	}
	if cfg.TokenFile == "" {
		return nil, errors.New("tools client: no token file")
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("tools client: CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("tools client: %s holds no PEM certificate", cfg.CAFile)
		}
		tlsCfg.RootCAs = pool
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	pooled := &http.Transport{
		Proxy: http.ProxyFromEnvironment, TLSClientConfig: tlsCfg, ForceAttemptHTTP2: true,
		MaxIdleConnsPerHost: 8, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
	}
	oneShot := pooled.Clone()
	oneShot.DisableKeepAlives = true
	return &Client{
		base: strings.TrimRight(u.String(), "/"), tokenFile: cfg.TokenFile,
		http:  &http.Client{Transport: pooled, Timeout: timeout, CheckRedirect: noRedirect},
		fresh: &http.Client{Transport: oneShot, Timeout: timeout, CheckRedirect: noRedirect},
	}, nil
}

// noRedirect keeps the token on the one host it was made for.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Catalog is GET /v1/catalog.
func (c *Client) Catalog(ctx context.Context, ids api.IDs) (api.Catalog, error) {
	var out api.Catalog
	err := c.do(ctx, http.MethodGet, api.PathCatalog, ids, "", nil, &out)
	return out, err
}

// Mode is GET /v1/mode. It is the one request kaddie-tools answers while
// Halted, so the harness learns of the halt from it.
func (c *Client) Mode(ctx context.Context, ids api.IDs) (api.Mode, error) {
	var out api.Mode
	err := c.do(ctx, http.MethodGet, api.PathMode, ids, "", nil, &out)
	return out, err
}

// Call is POST /v1/tools/{wireName}:call. catalogHash is the hash of the
// catalog the model was shown; kaddie-tools answers CatalogChanged when it no
// longer serves that tool as it was.
func (c *Client) Call(ctx context.Context, ids api.IDs, catalogHash, wireName string, args json.RawMessage) (api.CallResult, error) {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	body, err := json.Marshal(api.CallRequest{Arguments: args})
	if err != nil {
		return api.CallResult{}, fmt.Errorf("tools client: arguments are not JSON: %w", err)
	}
	var out api.CallResult
	path := api.PathCallPrefix + url.PathEscape(wireName) + api.PathCallSuffix
	err = c.do(ctx, http.MethodPost, path, ids, catalogHash, body, &out)
	return out, err
}

// SessionProposals is GET /v1/proposals?session=.
func (c *Client) SessionProposals(ctx context.Context, ids api.IDs) (api.Proposals, error) {
	return c.proposals(ctx, ids, "session", ids.Session)
}

// RunProposals is GET /v1/proposals?run=.
func (c *Client) RunProposals(ctx context.Context, ids api.IDs) (api.Proposals, error) {
	return c.proposals(ctx, ids, "run", ids.Run)
}

func (c *Client) proposals(ctx context.Context, ids api.IDs, by, id string) (api.Proposals, error) {
	var out api.Proposals
	err := c.do(ctx, http.MethodGet, api.PathProposals+"?"+by+"="+url.QueryEscape(id), ids, "", nil, &out)
	return out, err
}

// do sends the request and decodes a 2xx body into out. An error body is
// returned as *api.Error. A transport failure, RateLimited or a 503 other
// than Halted is tried once more on a new connection.
func (c *Client) do(ctx context.Context, method, path string, ids api.IDs, catalogHash string, body []byte, out any) error {
	err := c.once(ctx, c.http, method, path, ids, catalogHash, body, out)
	wait, retry := retryAfter(ctx, err)
	if !retry {
		return err
	}
	select {
	case <-ctx.Done():
		return err
	case <-time.After(wait):
	}
	return c.once(ctx, c.fresh, method, path, ids, catalogHash, body, out)
}

// retryAfter says whether err is worth one more try, and after how long.
func retryAfter(ctx context.Context, err error) (time.Duration, bool) {
	if err == nil || ctx.Err() != nil {
		return 0, false
	}
	var e *api.Error
	if errors.As(err, &e) {
		switch e.Reason {
		case api.ReasonRateLimited:
			if s, ok := e.Details["retryAfterSeconds"].(float64); ok && s > 0 {
				return min(time.Duration(s*float64(time.Second)), maxRetryWait), true
			}
			return retryPause, true
		case api.ReasonSourceUnavailable:
			return retryPause, true
		}
		return 0, false
	}
	var t *transportError
	return retryPause, errors.As(err, &t)
}

// transportError is a request that got no usable HTTP response.
type transportError struct{ err error }

func (e *transportError) Error() string { return "tools client: " + e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

func (c *Client) once(ctx context.Context, hc *http.Client, method, path string, ids api.IDs, catalogHash string, body []byte, out any) error {
	token, err := c.token()
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return fmt.Errorf("tools client: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(api.HeaderSession, ids.Session)
	req.Header.Set(api.HeaderRun, ids.Run)
	if catalogHash != "" {
		req.Header.Set(api.HeaderCatalog, catalogHash)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return &transportError{err: scrub(err)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return &transportError{err: scrub(err)}
	}
	if len(raw) > maxResponseBytes {
		return fmt.Errorf("tools client: response over %d bytes", maxResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		var eb api.ErrorBody
		if json.Unmarshal(raw, &eb) == nil && eb.Error.Reason != "" {
			e := eb.Error
			return &e
		}
		return fmt.Errorf("tools client: %s answered %d with no error body", c.base, resp.StatusCode)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("tools client: the response is not the expected JSON: %w", err)
	}
	return nil
}

// token reads the projected token, trimmed. It never leaves the process in an
// error text.
func (c *Client) token() (string, error) {
	b, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return "", fmt.Errorf("tools client: reading the token file: %w", err)
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", errors.New("tools client: the token file is empty")
	}
	return t, nil
}

// scrub drops the request URL net/http adds to its errors, which holds the
// query (a session or run ID) the log doesn't need.
func scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
