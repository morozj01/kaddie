package agent

import "time"

// Budget names, as budget_hit records and the wrap-up message give them: the
// configuration keys of base §10.1.
const (
	BudgetTurns       = "maxTurns"
	BudgetToolCalls   = "maxToolCalls"
	BudgetInputTokens = "maxInputTokensPerRun"
	BudgetWallClock   = "wallClock"
)

// Spent is the budget that ran out. Limit is in the budget's own unit; the
// wall clock's is seconds.
type Spent struct {
	Budget string
	Limit  int64
	Reason string
}

// Check returns the first budget st has spent at `now`, or nil. It is checked
// before every model call. The turn budget counts the call about to be made:
// the last turn is the wrap-up call (harness §4.3). Summarizations are not
// turns, because they leave no llm_turn record. A limit of zero is unlimited.
func (b Budgets) Check(st State, now time.Time) *Spent {
	switch {
	case b.MaxTurns > 0 && st.Counters.Turns+1 >= b.MaxTurns:
		return &Spent{BudgetTurns, int64(b.MaxTurns), ReasonMaxTurns}
	case b.MaxToolCalls > 0 && st.Counters.ToolCalls >= b.MaxToolCalls:
		return &Spent{BudgetToolCalls, int64(b.MaxToolCalls), ReasonMaxToolCalls}
	case b.MaxInputTokensPerRun > 0 && st.Counters.InputTokens >= b.MaxInputTokensPerRun:
		return &Spent{BudgetInputTokens, b.MaxInputTokensPerRun, ReasonMaxInputTokens}
	case b.WallClock > 0 && st.Elapsed(now) >= b.WallClock:
		return &Spent{BudgetWallClock, int64(b.WallClock / time.Second), ReasonWallClock}
	}
	return nil
}

// ProposalAllowed says whether the run may create another proposal; read is
// true for propose_read, which has its own count. The propose relay (T5.5)
// asks before it calls kaddie-tools.
func (b Budgets) ProposalAllowed(c Counters, read bool) bool {
	if read {
		return b.MaxReadProposals <= 0 || c.ReadProposals < b.MaxReadProposals
	}
	return b.MaxProposals <= 0 || c.Proposals < b.MaxProposals
}
