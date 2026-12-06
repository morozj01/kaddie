package agent

import (
	"strconv"

	"github.com/morozj01/kaddie/pkg/session"
)

// Placeholder is what the model sees in place of a cleared tool result
// (harness §4.6.2). The tool name is cut to attribute characters because
// callers may pass a name the model chose.
func Placeholder(tool string, bytes int) string {
	return "<cleared: " + attrValue(tool) + ", " + strconv.Itoa(bytes) + " bytes; re-run the tool for current state>"
}

func resultSize(r *session.ToolResultData) int { return len(r.Content) + len(r.Error) }

// Clearing is a plan to clear tool results: the seqs of the tool_result
// records and the rendered bytes it saves.
type Clearing struct {
	Seqs       []uint64
	SavedBytes int
}

// PlanClearing picks the tool results of this run's visible turns to clear
// (harness §4.6.2 step 1): every result with its content still shown except
// the `keep` most recent, which stay as they are. A result is a whole
// tool_call/tool_result pair's answer, and the call stays, so a pair is never
// split. A result no larger than its placeholder is left alone, so clearing
// never grows the context.
func PlanClearing(st State, keep int) Clearing {
	var results []*CallExchange
	covered := coveredTo(st)
	for i := range st.Turns {
		if st.Turns[i].Seq <= covered {
			continue
		}
		for j := range st.Turns[i].Calls {
			if c := &st.Turns[i].Calls[j]; c.Result != nil {
				results = append(results, c)
			}
		}
	}
	var plan Clearing
	for _, c := range results[:max(0, len(results)-keep)] {
		if c.Cleared {
			continue
		}
		shown, placeholder := len(resultOf(*c).Content), len(clearedContent(*c))
		if shown <= placeholder {
			continue
		}
		plan.Seqs = append(plan.Seqs, c.ResultSeq)
		plan.SavedBytes += shown - placeholder
	}
	return plan
}

func clearedContent(c CallExchange) string {
	c.Cleared = true
	return resultOf(c).Content
}

func coveredTo(st State) uint64 {
	if st.Summary == nil {
		return 0
	}
	return st.Summary.To
}
