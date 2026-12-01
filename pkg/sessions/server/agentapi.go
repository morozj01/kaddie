package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/session/queue"
)

// Agent operations (Session Store §7.4, §8.7). The caller is kaddie-agent;
// the lease token in Kaddie-Lease-Token fences every operation but ClaimRun.
// The kill switch refuses only ClaimRun: the other four still work in Halted
// so the agent can record its abort.

const (
	// LeaseTokenHeader carries the lease token.
	LeaseTokenHeader = "Kaddie-Lease-Token" //nolint:gosec // G101: a header name, not a credential.

	maxAppendBody = 2 << 20
	// readPageBytes is ReadRun's page size (harness §5.2).
	readPageBytes = 1 << 20
	// maxWaitSeconds is ClaimRun's long-poll ceiling (§8.7).
	maxWaitSeconds = 30
	maxThreadIDLen = 128
	maxTokenLen    = 256
)

func init() { registerRoutes((*Server).agentRoutes) }

func (s *Server) agentRoutes() []Route {
	return []Route{
		{Method: "POST", Path: "/v1/agent/claim", Op: "ClaimRun", Class: authn.RouteAgent, Write: true, Guarded: true, Handle: s.claimRun},
		{Method: "POST", Path: "/v1/agent/runs/{run}/heartbeat", Op: "Heartbeat", Class: authn.RouteAgent, Write: true, Handle: s.heartbeat},
		{Method: "GET", Path: "/v1/agent/runs/{run}/records", Op: "ReadRun", Class: authn.RouteAgent, Handle: s.readRun},
		{Method: "POST", Path: "/v1/agent/runs/{run}/records", Op: "Append", Class: authn.RouteAgent, Write: true, MaxBody: maxAppendBody, Handle: s.appendRecords},
		{Method: "POST", Path: "/v1/agent/runs/{run}/end", Op: "EndRun", Class: authn.RouteAgent, Write: true, Handle: s.endRun},
	}
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errInvalidArgument, fmt.Sprintf(format, args...))
}

func leaseToken(r *http.Request) (string, error) {
	v := r.Header.Values(LeaseTokenHeader)
	if len(v) != 1 || v[0] == "" || len(v[0]) > maxTokenLen {
		return "", invalid("exactly one %s header is required", LeaseTokenHeader)
	}
	return v[0], nil
}

// held reads the run id and lease token every lease-fenced operation needs.
func held(r *http.Request) (runID, token string, err error) {
	token, err = leaseToken(r)
	return r.PathValue("run"), token, err
}

type claimRequest struct {
	AgentThreadID string `json:"agentThreadId"`
	WaitSeconds   int    `json:"waitSeconds"`
}

type claimResponse struct {
	RunID         string           `json:"runId"`
	SessionID     string           `json:"sessionId"`
	Attempt       int              `json:"attempt"`
	LeaseToken    string           `json:"leaseToken"`
	LeaseSeconds  int              `json:"leaseSeconds"`
	SessionSource session.Source   `json:"sessionSource"`
	QueuedBy      session.QueuedBy `json:"queuedBy"`
}

func (s *Server) claimRun(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	var req claimRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if req.AgentThreadID == "" || len(req.AgentThreadID) > maxThreadIDLen {
		return invalid("agentThreadId is required and at most %d bytes", maxThreadIDLen)
	}
	if req.WaitSeconds < 0 || req.WaitSeconds > maxWaitSeconds {
		return invalid("waitSeconds must be 0 to %d", maxWaitSeconds)
	}

	ctx, stop := s.Life.DrainContext(r.Context())
	defer stop()
	c, err := s.Sched.Claim(ctx, req.AgentThreadID, time.Duration(req.WaitSeconds)*time.Second)
	switch {
	case err != nil && s.Life.Draining() && errors.Is(err, context.Canceled) && r.Context().Err() == nil:
		w.WriteHeader(http.StatusNoContent)
		return nil
	case err != nil:
		return err
	case c == nil:
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	s.audit("run.claimed", "runId", c.RunID, "sessionId", c.SessionID, "attempt", c.Attempt, "actor", authn.AgentUsername)
	writeJSON(w, http.StatusOK, claimResponse{
		RunID: c.RunID, SessionID: c.SessionID, Attempt: c.Attempt, LeaseToken: c.LeaseToken,
		LeaseSeconds: c.LeaseSeconds, SessionSource: c.SessionSource, QueuedBy: c.QueuedBy,
	})
	return nil
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	runID, token, err := held(r)
	if err != nil {
		return err
	}
	expiry, err := s.Sched.Heartbeat(r.Context(), runID, token)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"leaseExpiresAt": expiry.UTC().Format(time.RFC3339Nano)})
	return nil
}

type readResponse struct {
	Records []json.RawMessage `json:"records"`
	// NextSeq is the fromSeq of the next request: the seq of the last record
	// in this page, or fromSeq itself when the page is empty.
	NextSeq   uint64            `json:"nextSeq"`
	More      bool              `json:"more"`
	Integrity session.Integrity `json:"integrity"`
}

// readRun serves one page of the held run's session. fromSeq is exclusive
// (records with seq > fromSeq, harness §5.2); the journal takes the first seq
// wanted. It does not renew the lease and reads no session but the run's own.
func (s *Server) readRun(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	runID, token, err := held(r)
	if err != nil {
		return err
	}
	var fromSeq uint64
	if v := r.URL.Query().Get("fromSeq"); v != "" {
		if fromSeq, err = strconv.ParseUint(v, 10, 64); err != nil {
			return invalid("fromSeq must be a non-negative integer")
		}
	}
	sid, err := s.Sched.Held(runID, token)
	if err != nil {
		return err
	}
	page, err := s.Journal.Read(r.Context(), sid, fromSeq+1, 0, readPageBytes)
	if err != nil {
		return err
	}
	if _, err := s.Sched.Held(runID, token); err != nil {
		return err
	}
	resp := readResponse{Records: make([]json.RawMessage, len(page.Lines)), NextSeq: fromSeq, More: page.More, Integrity: page.Integrity}
	for i, l := range page.Lines {
		resp.Records[i] = l
	}
	if n := len(page.Records); n > 0 {
		resp.NextSeq = page.Records[n-1].Seq
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

type appendRequest struct {
	BatchSeq uint64         `json:"batchSeq"`
	Records  []appendRecord `json:"records"`
}

type appendRecord struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type appendResponse struct {
	FirstSeq uint64 `json:"firstSeq"`
	LastSeq  uint64 `json:"lastSeq"`
}

func (s *Server) appendRecords(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	runID, token, err := held(r)
	if err != nil {
		return err
	}
	var req appendRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	drafts := make([]session.Draft, len(req.Records))
	for i, rec := range req.Records {
		drafts[i] = session.Draft{Type: rec.Type, Data: rec.Data}
	}
	res, err := s.Sched.Append(r.Context(), runID, token, req.BatchSeq, drafts)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, appendResponse{FirstSeq: res.FirstSeq, LastSeq: res.LastSeq})
	return nil
}

type endRequest struct {
	Outcome session.Outcome `json:"outcome"`
	Reason  string          `json:"reason"`
	Summary string          `json:"summary"`
}

func (s *Server) endRun(w http.ResponseWriter, r *http.Request, _ authn.Principal) error {
	runID, token, err := held(r)
	if err != nil {
		return err
	}
	var req endRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	sid, _ := s.Sched.Held(runID, token) // for the audit event; a repeated EndRun no longer holds the run
	if err := s.Sched.EndRun(r.Context(), runID, token, queue.End{Outcome: req.Outcome, Reason: req.Reason, Summary: req.Summary}); err != nil {
		return err
	}
	s.audit("run.ended", "runId", runID, "sessionId", sid, "outcome", string(req.Outcome), "reason", req.Reason, "actor", authn.AgentUsername)
	writeJSON(w, http.StatusOK, struct{}{})
	return nil
}
