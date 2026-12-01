package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/session/queue"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
	"github.com/morozj01/kaddie/pkg/sessions/quota"
)

// ErrNotLeader and ErrNotReady are what the lifecycle gate answers: this
// process is not the leader (or is handing over), or is still rebuilding.
var (
	ErrNotLeader = errors.New("not the leader")
	ErrNotReady  = errors.New("rebuild in progress")
)

// errInvalidArgument is a malformed request body, header or parameter.
var errInvalidArgument = queue.ErrInvalidArgument

// errTooLargeBody is a request body over its route's limit.
var errTooLargeBody = journal.ErrTooLarge

// Error codes of Session Store §7.2.
const (
	CodeInvalidArgument       = "InvalidArgument"
	CodeUnauthenticated       = "Unauthenticated"
	CodeForbidden             = "Forbidden"
	CodeVisibilityDenied      = "VisibilityDenied"
	CodeNotFound              = "NotFound"
	CodeInvalidState          = "InvalidState"
	CodeHalted                = "Halted"
	CodeStaleLease            = "StaleLease"
	CodeTooLarge              = "TooLarge"
	CodeSessionTooLarge       = "SessionTooLarge"
	CodeInvalidRecord         = "InvalidRecord"
	CodeQuotaExceeded         = "QuotaExceeded"
	CodeNotLeader             = "NotLeader"
	CodeNotReady              = "NotReady"
	CodeStoreUnavailable      = "StoreUnavailable"
	CodeAuthorizerUnavailable = "AuthorizerUnavailable"
	// CodeInternal is outside §7.2: an error no package here declares.
	CodeInternal = "Internal"
)

type rule struct {
	target     error
	code       string
	status     int
	retryable  bool
	retryAfter bool
}

// errorTable is the one place errors from the journal, queue, authn and
// session packages become §7.2 codes. The first matching row wins, so a row
// for a specific error sits above rows for the errors it may wrap.
//
// Choices the spec leaves open: session.ErrIntegrity on a write is
// StoreUnavailable (the session refuses writes until an operator looks at
// it, and nothing was stored); queue.ErrBudget is QuotaExceeded although v1
// cannot raise it over the network; a cancelled or timed-out call is
// StoreUnavailable.
var errorTable = []rule{
	{target: ErrNotLeader, code: CodeNotLeader, status: http.StatusServiceUnavailable, retryable: true, retryAfter: true},
	{target: journal.ErrLostLeadership, code: CodeNotLeader, status: http.StatusServiceUnavailable, retryable: true, retryAfter: true},
	{target: ErrNotReady, code: CodeNotReady, status: http.StatusServiceUnavailable, retryable: true, retryAfter: true},
	{target: authn.ErrUnauthenticated, code: CodeUnauthenticated, status: http.StatusUnauthorized},
	{target: authn.ErrVisibilityDenied, code: CodeVisibilityDenied, status: http.StatusForbidden},
	{target: authn.ErrForbidden, code: CodeForbidden, status: http.StatusForbidden},
	{target: authn.ErrAuthorizerUnavailable, code: CodeAuthorizerUnavailable, status: http.StatusServiceUnavailable, retryable: true},
	{target: queue.ErrInvalidArgument, code: CodeInvalidArgument, status: http.StatusBadRequest},
	{target: journal.ErrNotFound, code: CodeNotFound, status: http.StatusNotFound},
	{target: queue.ErrHalted, code: CodeHalted, status: http.StatusConflict},
	{target: queue.ErrStaleLease, code: CodeStaleLease, status: http.StatusConflict},
	{target: queue.ErrInvalidState, code: CodeInvalidState, status: http.StatusConflict},
	{target: journal.ErrExists, code: CodeInvalidState, status: http.StatusConflict},
	{target: journal.ErrSessionTooLarge, code: CodeSessionTooLarge, status: http.StatusRequestEntityTooLarge},
	{target: journal.ErrTooLarge, code: CodeTooLarge, status: http.StatusRequestEntityTooLarge},
	{target: session.ErrInvalidRecord, code: CodeInvalidRecord, status: http.StatusUnprocessableEntity},
	{target: quota.ErrExceeded, code: CodeQuotaExceeded, status: http.StatusTooManyRequests, retryAfter: true},
	{target: queue.ErrBudget, code: CodeQuotaExceeded, status: http.StatusTooManyRequests, retryAfter: true},
	{target: journal.ErrStoreUnavailable, code: CodeStoreUnavailable, status: http.StatusServiceUnavailable, retryable: true},
	{target: session.ErrIntegrity, code: CodeStoreUnavailable, status: http.StatusServiceUnavailable, retryable: true},
	{target: context.DeadlineExceeded, code: CodeStoreUnavailable, status: http.StatusServiceUnavailable, retryable: true},
	{target: context.Canceled, code: CodeStoreUnavailable, status: http.StatusServiceUnavailable, retryable: true},
}

var internalRule = rule{code: CodeInternal, status: http.StatusInternalServerError}

func classify(err error) rule {
	for _, r := range errorTable {
		if errors.Is(err, r.target) {
			return r
		}
	}
	return internalRule
}

// Code returns the §7.2 code err maps to.
func Code(err error) string { return classify(err).code }

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

const maxMessageBytes = 300

// message is what the caller is told. An error a request can cause carries its
// reason, a code or an identifier and never a record or a token, by the rules
// of the packages that make it. A server-side failure gets only its code.
func message(r rule, err error) string {
	if r.status >= 500 && r.code != CodeNotLeader && r.code != CodeNotReady {
		return r.code
	}
	m := err.Error()
	if len(m) > maxMessageBytes {
		m = m[:maxMessageBytes]
	}
	return m
}

func writeError(w http.ResponseWriter, err error) rule {
	r := classify(err)
	if r.retryAfter {
		w.Header().Set("Retry-After", retryAfterSeconds(err))
	}
	writeJSON(w, r.status, errorBody{Error: errorDetail{Code: r.code, Message: message(r, err), Retryable: r.retryable}})
	return r
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func notFoundBody() errorBody {
	return errorBody{Error: errorDetail{Code: CodeNotFound, Message: "not found"}}
}

// retryAfterSeconds is the Retry-After value: what the error says when it
// knows how long to wait, one second otherwise.
func retryAfterSeconds(err error) string {
	var w interface{ RetryAfter() time.Duration }
	if errors.As(err, &w) {
		return strconv.Itoa(max(1, int(math.Ceil(w.RetryAfter().Seconds()))))
	}
	return "1"
}
