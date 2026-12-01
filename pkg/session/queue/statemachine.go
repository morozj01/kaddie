package queue

import (
	"errors"
	"fmt"

	"github.com/morozj01/kaddie/pkg/session"
)

var (
	// ErrInvalidState is a transition Session Store §5.2 does not table.
	ErrInvalidState = errors.New("queue: transition not allowed from the run's state")
	// ErrHalted is the kill switch refusing a start, resume, message or claim.
	ErrHalted = errors.New("queue: halted")
	// ErrStaleLease is a token that is not the run's current one, or a run
	// that is no longer held.
	ErrStaleLease = errors.New("queue: stale lease")
	// ErrInvalidArgument is a malformed request: bad batchSeq, reason or outcome.
	ErrInvalidArgument = errors.New("queue: invalid argument")
	// ErrBudget is the global trigger budget refusing a trigger-queued run.
	ErrBudget = errors.New("queue: trigger run budget exhausted")
)

// Event is something that happens to a run.
type Event string

const (
	EventClaim  Event = "Claim"
	EventStart  Event = "Start"
	EventExpire Event = "Expire"
	EventEnd    Event = "End"
	EventHalt   Event = "Halt"
)

// Events lists every event.
var Events = []Event{EventClaim, EventStart, EventExpire, EventEnd, EventHalt}

// Facts are what a rule may look at besides the state and the event.
type Facts struct {
	Attempt     int
	MaxAttempts int
	// Halted is the mode when the lease expired.
	Halted bool
	// Outcome and Reason are what the agent sent with EndRun.
	Outcome session.Outcome
	Reason  string
}

// Transition is the result of a tabled move: the next state, the record the
// scheduler writes for it (empty when none) and that record's reason code.
type Transition struct {
	To     session.RunState
	Record string
	Reason string
}

type rule func(Facts) (Transition, error)

func fixed(t Transition) rule { return func(Facts) (Transition, error) { return t, nil } }

func onExpire(f Facts) (Transition, error) {
	switch {
	case f.Halted:
		return Transition{To: session.RunStateAborted, Record: session.TypeRunEnded, Reason: session.ReasonHalted}, nil
	case f.Attempt < f.MaxAttempts:
		return Transition{To: session.RunStateQueued, Record: session.TypeRunQueued, Reason: session.ReasonLeaseLost}, nil
	}
	return Transition{To: session.RunStateFailed, Record: session.TypeRunEnded, Reason: session.ReasonResumeLimit}, nil
}

func onEnd(f Facts) (Transition, error) {
	if !f.Outcome.Valid() {
		return Transition{}, fmt.Errorf("%w: outcome %q", ErrInvalidArgument, f.Outcome)
	}
	if !session.ValidReason(f.Reason) {
		return Transition{}, fmt.Errorf("%w: reason %q", ErrInvalidArgument, f.Reason)
	}
	if f.Outcome == session.OutcomeAborted && f.Reason != session.ReasonHalted {
		return Transition{}, fmt.Errorf("%w: Aborted is only for reason %s", ErrInvalidArgument, session.ReasonHalted)
	}
	to := map[session.Outcome]session.RunState{
		session.OutcomeCompleted: session.RunStateCompleted,
		session.OutcomeFailed:    session.RunStateFailed,
		session.OutcomeAborted:   session.RunStateAborted,
	}[f.Outcome]
	return Transition{To: to, Record: session.TypeRunEnded, Reason: f.Reason}, nil
}

// table is Session Store §5.2. A pair that is not here is refused, which
// covers every move out of a terminal state and every move into Expired,
// a state that does not exist.
var table = map[session.RunState]map[Event]rule{
	session.RunStateQueued: {
		EventClaim: fixed(Transition{To: session.RunStateClaimed, Record: session.TypeRunClaimed}),
		EventHalt:  fixed(Transition{To: session.RunStateAborted, Record: session.TypeRunEnded, Reason: session.ReasonHalted}),
	},
	session.RunStateClaimed: {
		EventStart:  fixed(Transition{To: session.RunStateRunning}),
		EventExpire: onExpire,
		EventEnd:    onEnd,
	},
	session.RunStateRunning: {
		EventExpire: onExpire,
		EventEnd:    onEnd,
	},
}

// Next returns the transition ev causes in a run in state from, or
// ErrInvalidState when §5.2 has no such row.
func Next(from session.RunState, ev Event, f Facts) (Transition, error) {
	r, ok := table[from][ev]
	if !ok {
		return Transition{}, fmt.Errorf("%w: %s in %s", ErrInvalidState, ev, from)
	}
	return r(f)
}
