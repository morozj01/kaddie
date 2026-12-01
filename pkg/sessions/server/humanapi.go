package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/session/queue"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
	"github.com/morozj01/kaddie/pkg/sessionstore"
)

// Human write operations (Session Store §7.4, §8.1, §8.2, §8.6). The caller
// is kaddie-ui acting for the human in the assertion, whose username is the
// actor and the requester; no body field names either.

const (
	// maxInputBytes is the longest message text (§7.1, harness §5.7).
	maxInputBytes = 16 << 10
	// maxClientRequestIDLen bounds the dedupe key a client may send.
	maxClientRequestIDLen = 128

	reasonOperatorDelete = "OperatorDelete"
	userStatePrefix      = "usr_"
)

// userStateID is what DeleteSession accepts for a user state document.
var userStateID = regexp.MustCompile(`^usr_[A-Za-z0-9_-]{1,128}$`)

func init() { registerRoutes((*Server).humanWriteRoutes) }

func (s *Server) humanWriteRoutes() []Route {
	return []Route{
		{Method: "POST", Path: "/v1/sessions", Op: "StartSession", Class: authn.RouteHuman, Write: true, Guarded: true,
			Authorize: s.allow("create"), Handle: s.startSession},
		{Method: "POST", Path: "/v1/sessions/{id}/messages", Op: "PostMessage", Class: authn.RouteHuman, Write: true, Guarded: true,
			Authorize: s.mayPost, Handle: s.postMessage},
		{Method: "DELETE", Path: "/v1/sessions/{id}", Op: "DeleteSession", Class: authn.RouteHuman, Write: true,
			Authorize: s.allow("delete"), Handle: s.deleteSession},
	}
}

// allow is the route's SubjectAccessReview for verb on sresessions.
func (s *Server) allow(verb string) func(context.Context, authn.Principal, *http.Request) error {
	return func(ctx context.Context, p authn.Principal, _ *http.Request) error {
		return s.Authz.Allow(ctx, *p.Human, verb)
	}
}

// mayPost is PostMessage's authorization: create, then the visibility check
// on the session's own summary, so a session the caller cannot read is not
// written to.
func (s *Server) mayPost(ctx context.Context, p authn.Principal, r *http.Request) error {
	if err := s.Authz.Allow(ctx, *p.Human, "create"); err != nil {
		return err
	}
	var sum session.Summary
	err := s.Journal.Do(ctx, r.PathValue("id"), journal.MustExist, func(tx *journal.Tx) error {
		sum = tx.Summary()
		return nil
	})
	if err != nil {
		return err
	}
	return s.Authz.Visible(ctx, *p.Human, sum.ID, sum.Namespaces, sum.ClusterWide)
}

// checkInput is the validation both message-carrying operations share. Text
// over the limit is refused, never cut.
func checkInput(field, text, clientRequestID string) error {
	switch {
	case text == "":
		return invalid("%s is required", field)
	case len(text) > maxInputBytes:
		return fmt.Errorf("%w: %s is %d bytes, the limit is %d", journal.ErrTooLarge, field, len(text), maxInputBytes)
	case len(clientRequestID) > maxClientRequestIDLen:
		return invalid("clientRequestId is at most %d bytes", maxClientRequestIDLen)
	}
	return nil
}

type startSessionRequest struct {
	Message         string `json:"message"`
	ClientRequestID string `json:"clientRequestId"`
}

type startSessionResponse struct {
	SessionID string `json:"sessionId"`
	RunID     string `json:"runId"`
	Seq       uint64 `json:"seq"`
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	var req startSessionRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := checkInput("message", req.Message, req.ClientRequestID); err != nil {
		return err
	}
	user := p.Human.Username
	res, replayed := s.Sched.RememberedStart(req.ClientRequestID)
	if !replayed {
		slot, err := s.Quota.Reserve(user)
		if err != nil {
			return err
		}
		res, err = s.Sched.StartSession(r.Context(), queue.StartInput{Input: queue.Input{
			Source: session.SourceHuman, User: user, Text: req.Message, ClientRequestID: req.ClientRequestID,
		}})
		if err != nil {
			slot.Cancel()
			return err
		}
		slot.Commit(res.SessionID)
	}
	s.audit("session.started", "sessionId", res.SessionID, "runId", res.RunID, "actor", "human:"+user, "replayed", res.Replayed)
	writeJSON(w, http.StatusCreated, startSessionResponse{SessionID: res.SessionID, RunID: res.RunID, Seq: res.Seq})
	return nil
}

type postMessageRequest struct {
	Text            string `json:"text"`
	ClientRequestID string `json:"clientRequestId"`
}

type postMessageResponse struct {
	Seq             uint64 `json:"seq"`
	RunQueued       bool   `json:"runQueued"`
	FollowUpPending bool   `json:"followUpPending"`
}

func (s *Server) postMessage(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	var req postMessageRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := checkInput("text", req.Text, req.ClientRequestID); err != nil {
		return err
	}
	sid := r.PathValue("id")
	res, err := s.Sched.PostInput(r.Context(), sid, queue.Input{
		Source: session.SourceHuman, User: p.Human.Username, Text: req.Text, ClientRequestID: req.ClientRequestID,
	})
	if err != nil {
		return err
	}
	s.audit("session.message", "sessionId", sid, "seq", res.Seq, "runQueued", res.RunQueued, "actor", "human:"+p.Human.Username, "replayed", res.Replayed)
	writeJSON(w, http.StatusAccepted, postMessageResponse{Seq: res.Seq, RunQueued: res.RunQueued, FollowUpPending: res.FollowUpPending})
	return nil
}

// errImmutable is a driver's refusal to delete before the retention date: an
// InvalidState whose message is just Immutable.
type errImmutable struct{}

func (errImmutable) Error() string        { return "Immutable" }
func (errImmutable) Is(target error) bool { return target == queue.ErrInvalidState }

// deleteSession removes a session. The scheduler forgets the session's run in
// the same step, so a run still held gets StaleLease from the agent's next
// call, and followers learn of the delete from the journal's commit. An id
// with the usr_ prefix names a user state document instead.
func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request, p authn.Principal) error {
	id := r.PathValue("id")
	var err error
	if strings.HasPrefix(id, userStatePrefix) {
		err = s.deleteUserState(r.Context(), id)
	} else {
		err = s.Sched.DeleteSession(r.Context(), id)
	}
	if errors.Is(err, sessionstore.ErrImmutable) {
		err = errImmutable{}
	}
	if err != nil {
		return err
	}
	s.audit("session.deleted", "sessionId", id, "actor", "human:"+p.Human.Username, "reason", reasonOperatorDelete)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// deleteUserState removes the document, which v1 never writes, so there is
// usually nothing to remove.
func (s *Server) deleteUserState(ctx context.Context, id string) error {
	if !userStateID.MatchString(id) {
		return invalid("malformed user state id")
	}
	if s.Store == nil {
		return nil
	}
	if err := s.Store.Delete(ctx, sessionstore.SessionID(id)); err != nil {
		return fmt.Errorf("%w: delete: %w", journal.ErrStoreUnavailable, err)
	}
	return nil
}
