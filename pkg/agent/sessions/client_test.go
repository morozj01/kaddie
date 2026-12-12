package sessions

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
)

type fixture struct {
	srv       *httptest.Server
	client    *Client
	tokenFile string
	mu        sync.Mutex
	delays    []time.Duration
}

func newFixture(t *testing.T, h http.HandlerFunc) *fixture {
	t.Helper()
	f := &fixture{srv: httptest.NewTLSServer(h)}
	t.Cleanup(f.srv.Close)
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw})
	if err := os.WriteFile(ca, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	f.tokenFile = filepath.Join(dir, "token")
	f.setToken(t, "token-1")
	c, err := New(Config{Endpoint: f.srv.URL, TokenFile: f.tokenFile, CAFile: ca, RetryBase: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	c.sleep = func(_ context.Context, d time.Duration) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.delays = append(f.delays, d)
		return nil
	}
	f.client = c
	return f
}

func (f *fixture) setToken(t *testing.T, v string) {
	t.Helper()
	if err := os.WriteFile(f.tokenFile, []byte(v+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeErr(w http.ResponseWriter, status int, code string, retryable bool, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(agentwire.ErrorBody{Error: agentwire.ErrorDetail{Code: code, Message: code, Retryable: retryable}})
}

func TestClaimRunReturnsNilOnNoContentAndTheRunOtherwise(t *testing.T) {
	calls := 0
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req agentwire.ClaimRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.AgentThreadID != "thread-1" || req.WaitSeconds != 7 {
			t.Errorf("claim request %+v", req)
		}
		if calls == 1 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(agentwire.ClaimResponse{RunID: "run_1", SessionID: "ses_1", Attempt: 1, LeaseToken: "lease-1", LeaseSeconds: 60})
	})
	run, err := f.client.ClaimRun(context.Background(), "thread-1", 7*time.Second)
	if err != nil || run != nil {
		t.Fatalf("first claim = %v, %v; want nil, nil", run, err)
	}
	run, err = f.client.ClaimRun(context.Background(), "thread-1", 7*time.Second)
	if err != nil || run == nil || run.Claim.RunID != "run_1" {
		t.Fatalf("second claim = %+v, %v", run, err)
	}
}

func TestTheTokenFileIsReadOnEveryRequest(t *testing.T) {
	var seen []string
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusNoContent)
	})
	for _, tok := range []string{"token-1", "token-2"} {
		f.setToken(t, tok)
		if _, err := f.client.ClaimRun(context.Background(), "t", 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 2 || seen[0] != "Bearer token-1" || seen[1] != "Bearer token-2" {
		t.Errorf("Authorization headers = %v", seen)
	}
}

func TestRetryableErrorsAreRetriedHonouringRetryAfter(t *testing.T) {
	calls := 0
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls <= 2 {
			writeErr(w, http.StatusServiceUnavailable, "NotLeader", true, "3")
			return
		}
		_ = json.NewEncoder(w).Encode(agentwire.HeartbeatResponse{LeaseExpiresAt: "2026-01-01T00:00:00Z"})
	})
	run := &Run{Claim: agentwire.ClaimResponse{RunID: "run_1", LeaseToken: "l"}, c: f.client}
	if err := run.Heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || len(f.delays) != 2 {
		t.Fatalf("calls = %d, delays = %v", calls, f.delays)
	}
	for _, d := range f.delays {
		if d < 3*time.Second {
			t.Errorf("delay %s is shorter than Retry-After 3s", d)
		}
	}
}

func TestNonRetryableErrorsReturnAtOnce(t *testing.T) {
	calls := 0
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		writeErr(w, http.StatusConflict, "StaleLease", false, "")
	})
	run := &Run{Claim: agentwire.ClaimResponse{RunID: "run_1", LeaseToken: "l"}, c: f.client}
	err := run.EndRun(context.Background(), agentwire.EndRequest{})
	if !StaleLease(err) || calls != 1 || len(f.delays) != 0 {
		t.Fatalf("err = %v, calls = %d, delays = %v", err, calls, f.delays)
	}
}

func TestRetriesGiveUpAfterMaxRetries(t *testing.T) {
	calls := 0
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		writeErr(w, http.StatusServiceUnavailable, "StoreUnavailable", true, "")
	})
	run := &Run{Claim: agentwire.ClaimResponse{RunID: "run_1", LeaseToken: "l"}, c: f.client}
	if err := run.Heartbeat(context.Background()); Code(err) != "StoreUnavailable" {
		t.Fatalf("err = %v", err)
	}
	if calls != defaultMaxRetries+1 {
		t.Errorf("calls = %d, want %d", calls, defaultMaxRetries+1)
	}
}

func TestAppendRepeatsItsBatchSeqOnRetryAndAdvancesOnSuccess(t *testing.T) {
	var batches []uint64
	var lease []string
	fail := true
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var req agentwire.AppendRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		batches = append(batches, req.BatchSeq)
		lease = append(lease, r.Header.Get(agentwire.LeaseTokenHeader))
		if fail {
			fail = false
			writeErr(w, http.StatusServiceUnavailable, "StoreUnavailable", true, "")
			return
		}
		_ = json.NewEncoder(w).Encode(agentwire.AppendResponse{FirstSeq: 1, LastSeq: 1})
	})
	run := &Run{Claim: agentwire.ClaimResponse{RunID: "run_1", LeaseToken: "lease-x"}, c: f.client}
	rec := []agentwire.AppendRecord{{Type: "llm_turn", Data: json.RawMessage(`{}`)}}
	for range 2 {
		if _, err := run.Append(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}
	want := []uint64{1, 1, 2}
	if len(batches) != 3 || batches[0] != want[0] || batches[1] != want[1] || batches[2] != want[2] {
		t.Errorf("batchSeqs = %v, want %v", batches, want)
	}
	if lease[0] != "lease-x" {
		t.Errorf("lease header = %q", lease[0])
	}
}

func TestReadRunSendsFromSeqAndTheLease(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/agent/runs/run_1/records" || r.URL.Query().Get("fromSeq") != "41" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		if r.Header.Get(agentwire.LeaseTokenHeader) != "lease-x" {
			t.Errorf("lease header %q", r.Header.Get(agentwire.LeaseTokenHeader))
		}
		_ = json.NewEncoder(w).Encode(agentwire.ReadResponse{Records: []json.RawMessage{json.RawMessage(`{"seq":42}`)}, NextSeq: 42, Integrity: "Ok"})
	})
	run := &Run{Claim: agentwire.ClaimResponse{RunID: "run_1", LeaseToken: "lease-x"}, c: f.client}
	page, err := run.ReadRun(context.Background(), 41)
	if err != nil || page.NextSeq != 42 || len(page.Records) != 1 {
		t.Fatalf("page = %+v, %v", page, err)
	}
}

func TestNewRefusesAMissingOrEmptyCA(t *testing.T) {
	dir := t.TempDir()
	if _, err := New(Config{Endpoint: "https://x:8443", CAFile: filepath.Join(dir, "nope")}); err == nil {
		t.Error("a missing CA file was accepted")
	}
	empty := filepath.Join(dir, "empty")
	_ = os.WriteFile(empty, []byte("not pem"), 0o600)
	if _, err := New(Config{Endpoint: "https://x:8443", CAFile: empty}); err == nil {
		t.Error("a CA file with no certificate was accepted")
	}
	if _, err := New(Config{Endpoint: "http://x:8443", CAFile: empty}); err == nil {
		t.Error("a plain http endpoint was accepted")
	}
}
