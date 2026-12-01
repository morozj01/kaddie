package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/morozj01/kaddie/pkg/authn"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/session/queue"
	"github.com/morozj01/kaddie/pkg/sessions/journal"
)

// TestErrorTable_MatchesSessionStoreSection72 pins every row of the §7.2
// table to the error that produces it, including through wrapping.
func TestErrorTable_MatchesSessionStoreSection72(t *testing.T) {
	for _, tc := range []struct {
		err       error
		code      string
		status    int
		retryable bool
	}{
		{queue.ErrInvalidArgument, "InvalidArgument", 400, false},
		{authn.ErrUnauthenticated, "Unauthenticated", 401, false},
		{authn.ErrForbidden, "Forbidden", 403, false},
		{authn.ErrVisibilityDenied, "VisibilityDenied", 403, false},
		{journal.ErrNotFound, "NotFound", 404, false},
		{queue.ErrInvalidState, "InvalidState", 409, false},
		{journal.ErrExists, "InvalidState", 409, false},
		{queue.ErrHalted, "Halted", 409, false},
		{queue.ErrStaleLease, "StaleLease", 409, false},
		{journal.ErrTooLarge, "TooLarge", 413, false},
		{journal.ErrSessionTooLarge, "SessionTooLarge", 413, false},
		{session.ErrInvalidRecord, "InvalidRecord", 422, false},
		{queue.ErrBudget, "QuotaExceeded", 429, false},
		{ErrNotLeader, "NotLeader", 503, true},
		{journal.ErrLostLeadership, "NotLeader", 503, true},
		{ErrNotReady, "NotReady", 503, true},
		{journal.ErrStoreUnavailable, "StoreUnavailable", 503, true},
		{authn.ErrAuthorizerUnavailable, "AuthorizerUnavailable", 503, true},
		{session.ErrIntegrity, "StoreUnavailable", 503, true},
		{context.DeadlineExceeded, "StoreUnavailable", 503, true},
		{errors.New("something else"), "Internal", 500, false},
	} {
		for _, err := range []error{tc.err, fmt.Errorf("wrapped: %w", tc.err)} {
			r := classify(err)
			if r.code != tc.code || r.status != tc.status || r.retryable != tc.retryable {
				t.Errorf("%v: got %s %d retryable=%v, want %s %d retryable=%v", err, r.code, r.status, r.retryable, tc.code, tc.status, tc.retryable)
			}
		}
	}
	if classify(fmt.Errorf("%w: %w", journal.ErrLostLeadership, errors.New("conflict"))).status != http.StatusServiceUnavailable {
		t.Error("ErrLostLeadership with a cause must stay NotLeader")
	}
}
