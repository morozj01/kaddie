package queue_test

import (
	"errors"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
)

type pair struct {
	from session.RunState
	ev   queue.Event
	f    queue.Facts
}

func TestHS5_EveryStateEventPairIsTabledOrRefused(t *testing.T) {
	const max = 3
	q, c, r := session.RunStateQueued, session.RunStateClaimed, session.RunStateRunning
	end := func(o session.Outcome, reason string) queue.Facts {
		return queue.Facts{Outcome: o, Reason: reason}
	}
	expire := func(attempt int, halted bool) queue.Facts {
		return queue.Facts{Attempt: attempt, MaxAttempts: max, Halted: halted}
	}
	tabled := []struct {
		pair
		want queue.Transition
	}{
		{pair{q, queue.EventClaim, queue.Facts{}}, queue.Transition{To: c, Record: session.TypeRunClaimed}},
		{pair{q, queue.EventHalt, queue.Facts{}}, queue.Transition{To: session.RunStateAborted, Record: session.TypeRunEnded, Reason: session.ReasonHalted}},
		{pair{c, queue.EventStart, queue.Facts{}}, queue.Transition{To: r}},
		{pair{c, queue.EventExpire, expire(1, false)}, queue.Transition{To: q, Record: session.TypeRunQueued, Reason: session.ReasonLeaseLost}},
		{pair{r, queue.EventExpire, expire(2, false)}, queue.Transition{To: q, Record: session.TypeRunQueued, Reason: session.ReasonLeaseLost}},
		{pair{c, queue.EventExpire, expire(max, false)}, queue.Transition{To: session.RunStateFailed, Record: session.TypeRunEnded, Reason: session.ReasonResumeLimit}},
		{pair{r, queue.EventExpire, expire(max, false)}, queue.Transition{To: session.RunStateFailed, Record: session.TypeRunEnded, Reason: session.ReasonResumeLimit}},
		{pair{c, queue.EventExpire, expire(1, true)}, queue.Transition{To: session.RunStateAborted, Record: session.TypeRunEnded, Reason: session.ReasonHalted}},
		{pair{r, queue.EventExpire, expire(max, true)}, queue.Transition{To: session.RunStateAborted, Record: session.TypeRunEnded, Reason: session.ReasonHalted}},
		{pair{c, queue.EventEnd, end(session.OutcomeCompleted, "Done")}, queue.Transition{To: session.RunStateCompleted, Record: session.TypeRunEnded, Reason: "Done"}},
		{pair{r, queue.EventEnd, end(session.OutcomeCompleted, "Done")}, queue.Transition{To: session.RunStateCompleted, Record: session.TypeRunEnded, Reason: "Done"}},
		{pair{c, queue.EventEnd, end(session.OutcomeFailed, "ContextExhausted")}, queue.Transition{To: session.RunStateFailed, Record: session.TypeRunEnded, Reason: "ContextExhausted"}},
		{pair{r, queue.EventEnd, end(session.OutcomeFailed, "ContextExhausted")}, queue.Transition{To: session.RunStateFailed, Record: session.TypeRunEnded, Reason: "ContextExhausted"}},
		{pair{c, queue.EventEnd, end(session.OutcomeAborted, session.ReasonHalted)}, queue.Transition{To: session.RunStateAborted, Record: session.TypeRunEnded, Reason: session.ReasonHalted}},
		{pair{r, queue.EventEnd, end(session.OutcomeAborted, session.ReasonHalted)}, queue.Transition{To: session.RunStateAborted, Record: session.TypeRunEnded, Reason: session.ReasonHalted}},
	}

	allowed := map[[2]string]bool{}
	for _, tc := range tabled {
		allowed[[2]string{string(tc.from), string(tc.ev)}] = true
		got, err := queue.Next(tc.from, tc.ev, tc.f)
		if err != nil || got != tc.want {
			t.Errorf("%s %s: got %+v, %v want %+v", tc.from, tc.ev, got, err, tc.want)
		}
	}

	states := []session.RunState{
		session.RunStateQueued, session.RunStateClaimed, session.RunStateRunning,
		session.RunStateCompleted, session.RunStateFailed, session.RunStateAborted,
		session.RunState("Expired"),
	}
	for _, from := range states {
		for _, ev := range queue.Events {
			if allowed[[2]string{string(from), string(ev)}] {
				continue
			}
			f := queue.Facts{Attempt: 1, MaxAttempts: max, Outcome: session.OutcomeCompleted, Reason: "Done"}
			if _, err := queue.Next(from, ev, f); !errors.Is(err, queue.ErrInvalidState) {
				t.Errorf("%s %s: err %v, want ErrInvalidState", from, ev, err)
			}
		}
	}

	if session.RunState("Expired").Valid() {
		t.Error("Expired is a valid run state")
	}
	for _, tc := range tabled {
		if tc.want.To == "Expired" {
			t.Errorf("%s %s leads to Expired", tc.from, tc.ev)
		}
	}
}

func TestHS5_TerminalRunsNeverChange(t *testing.T) {
	for _, from := range []session.RunState{session.RunStateCompleted, session.RunStateFailed, session.RunStateAborted} {
		for _, ev := range queue.Events {
			if _, err := queue.Next(from, ev, queue.Facts{Attempt: 1, MaxAttempts: 3, Outcome: session.OutcomeCompleted, Reason: "Done"}); !errors.Is(err, queue.ErrInvalidState) {
				t.Errorf("%s %s: %v", from, ev, err)
			}
		}
	}
}

func TestEndRefusesWhatTheAgentMayNotSend(t *testing.T) {
	for name, f := range map[string]queue.Facts{
		"aborted for another reason": {Outcome: session.OutcomeAborted, Reason: "UserStopped"},
		"unknown outcome":            {Outcome: "Expired", Reason: "Done"},
		"reason with a digit":        {Outcome: session.OutcomeCompleted, Reason: "Done2"},
		"empty reason":               {Outcome: session.OutcomeFailed},
	} {
		if _, err := queue.Next(session.RunStateRunning, queue.EventEnd, f); !errors.Is(err, queue.ErrInvalidArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
