// Package sessions is kaddie-agent's client for the agent operations of
// kaddie-sessions (harness §5.2, Session Store §8.7). It speaks the
// agentwire contract over TLS, reads the projected token file on every request
// because the kubelet rotates it, and retries what is safe to retry: every
// agent operation is (Session Store §7.3).
package sessions

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/morozj01/kaddie/pkg/sessions/agentwire"
)

// Config locates kaddie-sessions and the credentials the agent presents.
type Config struct {
	// Endpoint is the base URL, e.g. https://kaddie-sessions.kaddie-system.svc:8443.
	Endpoint string
	// TokenFile holds the projected ServiceAccount token (audience
	// kaddie-sessions); it is re-read on every request.
	TokenFile string
	// CAFile is the CA certificate that verifies the server.
	CAFile string
	// Timeout bounds one request. A ClaimRun request adds its wait.
	Timeout time.Duration
	// MaxRetries bounds the retries of one operation; 0 means 5.
	MaxRetries int
	// RetryBase is the first backoff; 0 means 500ms. Backoff doubles up to 10s.
	RetryBase time.Duration
}

const (
	defaultTimeout    = 30 * time.Second
	defaultMaxRetries = 5
	defaultRetryBase  = 500 * time.Millisecond
	maxBackoff        = 10 * time.Second
	maxRetryAfter     = time.Minute
	maxErrorBody      = 64 << 10
)

// Client talks to kaddie-sessions.
type Client struct {
	cfg   Config
	base  *url.URL
	http  *http.Client
	sleep func(ctx context.Context, d time.Duration) error
}

// New builds a client. It fails when the CA file can't be read or holds no
// certificate, so a missing mount stops the agent at startup.
func New(cfg Config) (*Client, error) {
	base, err := url.Parse(cfg.Endpoint)
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return nil, fmt.Errorf("kaddie-sessions endpoint %q must be an https URL", cfg.Endpoint)
	}
	pem, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("kaddie-sessions CA file: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("kaddie-sessions CA file %s holds no certificate", cfg.CAFile)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = defaultMaxRetries
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = defaultRetryBase
	}
	return &Client{
		cfg:  cfg,
		base: base,
		http: &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		}},
		sleep: sleepCtx,
	}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Error is an error body kaddie-sessions answered with.
type Error struct {
	Status     int
	Code       string
	Message    string
	Retryable  bool
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	return fmt.Sprintf("kaddie-sessions %s (HTTP %d): %s", e.Code, e.Status, e.Message)
}

// Code reports the Session Store §7.2 code of err, or "" when err isn't an *Error.
func Code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// StaleLease reports whether the run's lease is gone: another agent holds the
// run, or it ended. The agent must stop writing to it.
func StaleLease(err error) bool { return Code(err) == "StaleLease" }

// Run is one claimed run: the claim and the lease operations bound to it.
type Run struct {
	Claim agentwire.ClaimResponse

	c        *Client
	mu       sync.Mutex
	batchSeq uint64
}

// ClaimRun long-polls for the next eligible run. It returns nil, nil when
// nothing became eligible within wait.
func (c *Client) ClaimRun(ctx context.Context, threadID string, wait time.Duration) (*Run, error) {
	secs := int(wait / time.Second)
	body := agentwire.ClaimRequest{AgentThreadID: threadID, WaitSeconds: min(secs, agentwire.MaxWaitSeconds)}
	var resp agentwire.ClaimResponse
	status, err := c.do(ctx, http.MethodPost, agentwire.PathClaim, "", "", body, &resp, c.cfg.Timeout+wait)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	return &Run{Claim: resp, c: c}, nil
}

// Heartbeat renews the lease.
func (r *Run) Heartbeat(ctx context.Context) error {
	_, err := r.c.do(ctx, http.MethodPost, agentwire.PathHeartbeat, r.Claim.RunID, r.Claim.LeaseToken, struct{}{}, &agentwire.HeartbeatResponse{}, r.c.cfg.Timeout)
	return err
}

// ReadRun returns one page of the run's session with seq > fromSeq.
func (r *Run) ReadRun(ctx context.Context, fromSeq uint64) (agentwire.ReadResponse, error) {
	var resp agentwire.ReadResponse
	path := agentwire.PathRecords + "?fromSeq=" + strconv.FormatUint(fromSeq, 10)
	_, err := r.c.do(ctx, http.MethodGet, path, r.Claim.RunID, r.Claim.LeaseToken, nil, &resp, r.c.cfg.Timeout)
	return resp, err
}

// Append appends records under the next batchSeq of this attempt. A retry
// inside the call repeats the same batchSeq, so a lost response stores the
// batch once; the counter advances only when the batch is stored.
func (r *Run) Append(ctx context.Context, recs []agentwire.AppendRecord) (agentwire.AppendResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var resp agentwire.AppendResponse
	body := agentwire.AppendRequest{BatchSeq: r.batchSeq + 1, Records: recs}
	if _, err := r.c.do(ctx, http.MethodPost, agentwire.PathRecords, r.Claim.RunID, r.Claim.LeaseToken, body, &resp, r.c.cfg.Timeout); err != nil {
		return resp, err
	}
	r.batchSeq++
	return resp, nil
}

// EndRun ends the run.
func (r *Run) EndRun(ctx context.Context, req agentwire.EndRequest) error {
	_, err := r.c.do(ctx, http.MethodPost, agentwire.PathEnd, r.Claim.RunID, r.Claim.LeaseToken, req, &struct{}{}, r.c.cfg.Timeout)
	return err
}

func (c *Client) do(ctx context.Context, method, path, runID, lease string, body, out any, timeout time.Duration) (int, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return 0, err
		}
	}
	path = strings.ReplaceAll(path, "{run}", url.PathEscape(runID))
	var lastErr error
	for attempt := 0; ; attempt++ {
		status, retryAfter, err := c.once(ctx, method, path, lease, payload, out, timeout)
		if err == nil {
			return status, nil
		}
		lastErr = err
		var apiErr *Error
		retryable := !errors.As(err, &apiErr) || apiErr.Retryable
		if !retryable || ctx.Err() != nil || attempt >= c.cfg.MaxRetries {
			return status, lastErr
		}
		delay := min(c.cfg.RetryBase<<attempt, maxBackoff)
		delay = max(delay, min(retryAfter, maxRetryAfter))
		if err := c.sleep(ctx, delay); err != nil {
			return status, lastErr
		}
	}
}

func (c *Client) once(ctx context.Context, method, path, lease string, payload []byte, out any, timeout time.Duration) (int, time.Duration, error) {
	token, err := os.ReadFile(c.cfg.TokenFile)
	if err != nil {
		return 0, 0, fmt.Errorf("kaddie-sessions token file: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, bytes.NewReader(payload))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	if lease != "" {
		req.Header.Set(agentwire.LeaseTokenHeader, lease)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("kaddie-sessions request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return resp.StatusCode, 0, fmt.Errorf("kaddie-sessions response: %w", err)
	}
	if resp.StatusCode == http.StatusNoContent {
		return resp.StatusCode, 0, nil
	}
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, retryAfterOf(resp), decodeError(resp, raw)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return resp.StatusCode, 0, fmt.Errorf("kaddie-sessions response: %w", err)
	}
	return resp.StatusCode, 0, nil
}

// maxResponseBytes bounds a response body: a ReadRun page is at most 1 MiB
// of records plus the envelope.
const maxResponseBytes = 4 << 20

func retryAfterOf(resp *http.Response) time.Duration {
	secs, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil || secs < 0 {
		return 0
	}
	return time.Duration(secs) * time.Second
}

func decodeError(resp *http.Response, raw []byte) error {
	e := &Error{Status: resp.StatusCode, RetryAfter: retryAfterOf(resp)}
	var body agentwire.ErrorBody
	if json.Unmarshal(raw, &body) == nil && body.Error.Code != "" {
		e.Code, e.Message, e.Retryable = body.Error.Code, body.Error.Message, body.Error.Retryable
		return e
	}
	e.Code = "Unknown"
	e.Message = strings.TrimSpace(string(raw[:min(len(raw), maxErrorBody)]))
	e.Retryable = resp.StatusCode >= 500
	return e
}
