package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
)

func recallArgs(from, to uint64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"fromSeq":%d,"toSeq":%d}`, from, to))
}

func TestRecallReturnsTheSessionsOwnRecordsInTheRange(t *testing.T) {
	h := newMockHarness(t, nil)
	for i := range 10 {
		h.conn.seed(t, "run_0", Actor, session.TypeLLMTurn, session.LLMTurn{AssistantText: fmt.Sprintf("RECALL-%d", i)})
	}
	h.conn.pageSize = 3
	env := MemoryEnv{Read: h.conn.ReadRun}

	out, err := recall(context.Background(), env, recallArgs(7, 10))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[seq 7 llm_turn run run_0]", "[seq 8 ", "[seq 9 ", "[seq 10 "} {
		if !strings.Contains(out.Content, want) {
			t.Errorf("recall(7,10) lacks %q:\n%s", want, out.Content)
		}
	}
	if strings.Contains(out.Content, "[seq 6 ") || strings.Contains(out.Content, "[seq 11 ") {
		t.Errorf("recall(7,10) went outside the range:\n%s", out.Content)
	}
	if out, _ := recall(context.Background(), env, recallArgs(0, 1)); !strings.HasPrefix(out.Content, "[seq 1 session_started ") {
		t.Errorf("recall(0,1) = %.80q", out.Content)
	}
	if out, _ := recall(context.Background(), env, recallArgs(500, 600)); !strings.Contains(out.Content, "no records between seq 500 and 600") {
		t.Errorf("recall of an empty range = %q", out.Content)
	}
	if _, err := recall(context.Background(), env, recallArgs(5, 4)); err == nil {
		t.Error("toSeq below fromSeq was served")
	}
	if _, err := recall(context.Background(), MemoryEnv{Read: func(context.Context, uint64) (r agentwire.ReadResponse, err error) {
		return r, fmt.Errorf("store down")
	}}, recallArgs(1, 2)); err == nil {
		t.Error("a failed read was reported as an empty range")
	}
}

func TestRecallCapsAResultAt64KiBAndSaysWhereToContinue(t *testing.T) {
	h := newMockHarness(t, nil)
	for i := range 40 {
		h.conn.seed(t, "run_0", Actor, session.TypeLLMTurn, session.LLMTurn{AssistantText: fmt.Sprintf("R%02d ", i) + strings.Repeat("x", 4<<10)})
	}
	h.conn.pageSize = 7
	env := MemoryEnv{Read: h.conn.ReadRun}

	var seen int
	from := uint64(5)
	for rounds := 0; rounds < 10; rounds++ {
		out, err := recall(context.Background(), env, recallArgs(from, 1000))
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Content) > MaxRecallBytes {
			t.Fatalf("a result of %d bytes is over the 64 KiB cap", len(out.Content))
		}
		seen += strings.Count(out.Content, "[seq ")
		i := strings.LastIndex(out.Content, "Call recall_records again from ")
		if i < 0 {
			break
		}
		var next uint64
		if _, err := fmt.Sscanf(out.Content[i:], "Call recall_records again from %d", &next); err != nil || next <= from {
			t.Fatalf("the continuation point is %d after %d: %v", next, from, err)
		}
		from = next
	}
	if seen != 40 {
		t.Errorf("paging through the range returned %d of the 40 records", seen)
	}
}

func TestRecallCutsASingleRecordLargerThanTheCap(t *testing.T) {
	h := newMockHarness(t, nil)
	h.conn.seed(t, "run_0", Actor, session.TypeLLMTurn, session.LLMTurn{AssistantText: strings.Repeat("y", 100<<10)})
	out, err := recall(context.Background(), MemoryEnv{Read: h.conn.ReadRun}, recallArgs(5, 5))
	if err != nil || len(out.Content) > MaxRecallBytes || !strings.Contains(out.Content, "shown cut") {
		t.Errorf("%d bytes, %v", len(out.Content), err)
	}
}

func TestRecallResultReachesTheModelInsideADataBlock(t *testing.T) {
	h := newMockHarness(t, nil,
		mcalls("", 100, 10, call("r1", ToolRecallRecords, `{"fromSeq":1,"toSeq":2}`)),
		msay("done", 100, 10),
	)
	h.conn.seed(t, "", "human:alice", session.TypeMessage, session.Message{Text: "RECALLED-MESSAGE"})
	h.mustRun()
	reqs := h.mock().Requests()
	seen, content := resultIn(reqs[1], "r1")
	outside, inside := splitFences(t, content)
	if !seen || strings.TrimSpace(outside) != "" || len(inside) != 1 || !strings.Contains(inside[0], "[seq 1 session_started") {
		t.Errorf("recall result in the next request = %q", content)
	}
	st := foldAll(t, h.conn.all(), "run_1")
	if st.Counters.ToolCalls != 1 {
		t.Errorf("counters = %+v", st.Counters)
	}
}

func TestRecallArgumentsAreCheckedAgainstTheSchema(t *testing.T) {
	h := newMockHarness(t, nil,
		mcalls("", 100, 10, call("r1", ToolRecallRecords, `{"fromSeq":-1,"toSeq":2}`), call("r2", ToolRecallRecords, `{"fromSeq":1}`),
			call("r3", ToolRecallRecords, `{"fromSeq":1,"toSeq":2,"session":"ses_other"}`)),
		msay("done", 100, 10),
	)
	h.mustRun()
	for _, r := range records[session.ToolResultData](h.conn, session.TypeToolResult) {
		if r.Outcome != session.ToolOutcomeRefused {
			t.Errorf("%s = %+v, want a refusal", r.CallID, r)
		}
	}
}
