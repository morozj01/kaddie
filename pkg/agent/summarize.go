package agent

import (
	"strings"

	"github.com/morozj01/kaddie/pkg/llm"
)

// MaxSummaryBytes cuts a summarization reply (harness §4.6.2, Appendix A: at
// most 16 KiB).
const MaxSummaryBytes = 16 << 10

// Budgets a run ends ContextExhausted on (harness §4.6.2 step 3): the
// summarizations it may make are spent, or there is nothing left to summarize.
const (
	BudgetCompactions = "maxCompactionsPerRun"
	BudgetContext     = "contextWindowTokens"
)

// Cut is the part of the run a summarization replaces: this run's visible
// turns but the last `keepRecentTurns`, whole turns only, so no call is parted
// from its result.
type Cut struct {
	// Turns is how many of st.Turns are covered, counting the ones an earlier
	// summary already covers.
	Turns int
	// From and To are the seqs of the first record of the run's first turn and
	// the last record of the last covered turn. A later summary covers the
	// earlier one, so From is always the run's first turn.
	From, To uint64
}

// PlanSummary returns the cut, or false when no turn is left to cover.
func PlanSummary(st State, keep int) (Cut, bool) {
	covered := coveredTo(st)
	visible := 0
	for _, t := range st.Turns {
		if t.Seq > covered {
			visible++
		}
	}
	n := visible - keep
	if n <= 0 {
		return Cut{}, false
	}
	idx := len(st.Turns) - visible + n // one past the last covered turn
	to := st.Turns[idx-1].lastSeq()
	return Cut{Turns: idx, From: st.Turns[0].Seq, To: to}, true
}

// lastSeq is the seq of the newest record of the turn: its llm_turn, or the
// last call or result it announced.
func (t Turn) lastSeq() uint64 {
	last := t.Seq
	for _, c := range t.Calls {
		last = max(last, c.CallSeq, c.ResultSeq)
	}
	return last
}

// SummaryRequest is the summarization call (design: Summarization call): the
// run's static prefix and tool list, the messages up to the cut as the model
// has seen them, then the fixed prompt. It reads only the state and Static.
func SummaryRequest(st State, s Static, cut Cut) llm.Request {
	covered := st
	covered.Turns = st.Turns[:cut.Turns]
	covered.BudgetHit = nil
	req := Render(covered, s)
	req.Messages = appendUserText(req.Messages, s.Summarize)
	return req
}

// WithSummary is st as it renders once the summary of cut stands in for the
// covered turns, without recording it.
func WithSummary(st State, cut Cut, text string) State {
	st.Summary = &Summary{From: cut.From, To: cut.To, Text: text}
	return st
}

// SummaryText turns a model reply into the stored summary: cut at 16 KiB with
// control and invisible characters removed. The reply is untrusted LLM output
// and nothing acts on it.
func SummaryText(reply string) string {
	return strings.TrimSpace(cutUTF8(StripInvisible(reply), MaxSummaryBytes))
}
