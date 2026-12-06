package agent

import (
	"strconv"

	"github.com/morozj01/kaddie/pkg/session"
)

// Tail selects the verbatim tail of harness §4.6.1 part 4: the newest
// `records` records of earlier runs and at most `bytes` rendered bytes, cut so
// that no tool_call is parted from its tool_result and no llm_turn from the
// tool_calls and tool_results of its calls. It returns the longest valid
// suffix that fits, which may be empty.
func Tail(earlier []session.Record, records, bytes int) []session.Record {
	head := unitHeads(earlier)
	minHead := len(earlier)
	count, size := 0, 0
	best := len(earlier)
	for start := len(earlier) - 1; start >= 0; start-- {
		count++
		size += len(RenderRecord(earlier[start]))
		if count > records || size > bytes {
			break
		}
		minHead = min(minHead, head[start])
		if minHead >= start {
			best = start
		}
	}
	return earlier[best:]
}

// unitHeads gives, for each record, the index of the first record of its unit:
// the llm_turn that announced a call, or the earliest record carrying a call
// ID, within one run.
func unitHeads(recs []session.Record) []int {
	type key struct{ run, call string }
	first := map[key]int{}
	head := make([]int, len(recs))
	for i, r := range recs {
		head[i] = i
		switch r.Type {
		case session.TypeLLMTurn:
			if d, ok := decode[session.LLMTurn](r); ok {
				for _, c := range d.ToolCalls {
					if _, seen := first[key{r.Run, c.ID}]; !seen {
						first[key{r.Run, c.ID}] = i
					}
				}
			}
		case session.TypeToolCall:
			if d, ok := decode[session.ToolCallData](r); ok {
				head[i] = pair(first, key{r.Run, d.CallID}, i)
			}
		case session.TypeToolResult:
			if d, ok := decode[session.ToolResultData](r); ok {
				head[i] = pair(first, key{r.Run, d.CallID}, i)
			}
		}
	}
	return head
}

func pair[K comparable](first map[K]int, k K, i int) int {
	if h, ok := first[k]; ok {
		return h
	}
	first[k] = i
	return i
}

// RenderRecord renders one record of an earlier run for the tail: a header
// line naming it, then its data as stored.
func RenderRecord(r session.Record) string {
	return "[seq " + strconv.FormatUint(r.Seq, 10) + " " + r.Type + " run " + r.Run + "]\n" + string(r.Data) + "\n"
}

// RenderTail renders the tail as the content of one data block.
func RenderTail(recs []session.Record) string {
	var out []byte
	for _, r := range recs {
		out = append(out, RenderRecord(r)...)
	}
	return string(out)
}
