package agent

import (
	"encoding/json"
	"slices"
	"sort"
	"time"

	"github.com/morozj01/kaddie/pkg/session"
)

// Bounds on what State keeps of a session that may hold 64 MiB: the newest of
// each. Header and tail never reach further back than these.
const (
	maxInputsKept  = 1000
	maxEarlierKept = 2000
)

// Input is a message or signal of the session, as stored.
type Input struct {
	Seq   uint64
	TS    string
	Actor string
	Type  string
	Data  json.RawMessage
}

// CallExchange is one tool call of a turn, with its records once they exist.
type CallExchange struct {
	ID        string
	Name      string
	Arguments json.RawMessage

	Call      *session.ToolCallData
	CallSeq   uint64
	Result    *session.ToolResultData
	ResultSeq uint64
	// Cleared is set by a Cleared compaction: the model sees a placeholder in
	// place of the result's content (harness §4.6.2).
	Cleared bool
}

// Turn is one llm_turn of this run.
type Turn struct {
	Seq          uint64
	Text         string
	WrapUp       bool
	InputTokens  int64
	OutputTokens int64
	Calls        []CallExchange
}

// Created is a proposal_created record: the session's copy of a proposal.
type Created struct {
	Seq uint64
	TS  string
	Run string
	session.ProposalCreatedData
}

// CaseFile is the latest case_file record of the session.
type CaseFile struct {
	Seq      uint64
	Version  int
	Document json.RawMessage
}

// Summary is the latest Summarized compaction of this run: Text stands in for
// every turn up to To (harness §4.6.2). A later summary covers the earlier one
// too, so only the latest is kept.
type Summary struct {
	Seq      uint64
	From, To uint64
	Text     string
}

// Counters are the per-run counts the budgets read, rebuilt from records.
type Counters struct {
	Turns         int
	ToolCalls     int
	InputTokens   int64
	Proposals     int
	ReadProposals int
	Compactions   int
}

// State is a run's state: a fold of the session's records by Apply. Slices are
// shared by value copies, so a caller passes a State to Apply and uses only the
// result.
type State struct {
	Session string
	Run     string
	Attempt int

	Started     *session.SessionStarted
	Inputs      []Input
	Namespaces  []string
	ClusterWide bool
	Created     []Created
	CaseFile    *CaseFile
	// Earlier holds the records of earlier runs a verbatim tail may carry.
	Earlier []session.Record

	Turns []Turn
	// Summary replaces the run's turns up to Summary.To in what the model sees.
	Summary   *Summary
	Counters  Counters
	BudgetHit *session.BudgetHitData
	Assembled *session.ContextAssembledData
	Ended     bool
	LastSeq   uint64

	runningBefore time.Duration
	attemptStart  time.Time
	attemptLast   time.Time

	lastTurnTokens int64
	bytesSince     int
	pending        string
}

// NewState starts the fold for one run.
func NewState(sessionID, runID string) State { return State{Session: sessionID, Run: runID} }

// tailTypes are the records of earlier runs a verbatim tail carries; the
// others are bookkeeping (queue records, context_assembled, case_file, which
// has its own slot, run_resumed).
var tailTypes = []string{
	session.TypeLLMTurn, session.TypeToolCall, session.TypeToolResult,
	session.TypeProposalCreated, session.TypeProposalUpdate, session.TypeBudgetHit, session.TypeRunEnded,
}

// The tools that create proposals (harness §4.7.2 step 4). propose_read counts
// against the read-proposal budget, the other two against the proposal budget
// (base §10.1).
const (
	ToolPropose     = "propose"
	ToolProposeRead = "propose_read"
	ToolProposeGit  = "propose_git"
)

// proposalTool says whether a wire name creates proposals, and whether it
// counts against the read-proposal budget.
func proposalTool(name string) (is, read bool) {
	switch name {
	case ToolPropose, ToolProposeGit:
		return true, false
	case ToolProposeRead:
		return true, true
	}
	return false, false
}

// Apply folds one record into the state. A record whose data doesn't parse is
// skipped: records are written by this agent or by kaddie-sessions, and a
// reducer that refused one could not rebuild a run.
func Apply(st State, rec session.Record) State {
	st.LastSeq = rec.Seq
	mine := rec.Run == st.Run && rec.Run != ""
	ts, _ := time.Parse(time.RFC3339Nano, rec.TS)

	switch rec.Type {
	case session.TypeSessionStarted:
		if d, ok := decode[session.SessionStarted](rec); ok {
			st.Started = &d
		}
		return st
	case session.TypeMessage, session.TypeSignal:
		st.Inputs = append(st.Inputs, Input{Seq: rec.Seq, TS: rec.TS, Actor: rec.Actor, Type: rec.Type, Data: rec.Data})
		if len(st.Inputs) > maxInputsKept {
			st.Inputs = slices.Clone(st.Inputs[len(st.Inputs)-maxInputsKept:])
		}
		return st
	case session.TypeCaseFile:
		if d, ok := decode[session.CaseFileData](rec); ok {
			st.CaseFile = &CaseFile{Seq: rec.Seq, Version: d.Version, Document: d.Document}
		}
		return st
	case session.TypeProposalCreated:
		d, ok := decode[session.ProposalCreatedData](rec)
		if !ok {
			return st
		}
		st.Created = append(st.Created, Created{Seq: rec.Seq, TS: rec.TS, Run: rec.Run, ProposalCreatedData: d})
		if mine {
			if st.pending == ToolProposeRead || (st.pending == "" && isReadRoleProposal(d.Spec)) {
				st.Counters.ReadProposals++
			} else {
				st.Counters.Proposals++
			}
		}
	case session.TypeToolCall:
		if d, ok := decode[session.ToolCallData](rec); ok {
			st = applyAttribution(st, d)
			if mine {
				st.Counters.ToolCalls++
				st.pending = d.Tool
				if ex := st.exchange(d.CallID); ex != nil {
					ex.Call, ex.CallSeq = &d, rec.Seq
				}
			}
		}
	}

	if !mine {
		if rec.Run != "" && slices.Contains(tailTypes, rec.Type) {
			st.Earlier = append(st.Earlier, rec)
			if len(st.Earlier) > maxEarlierKept {
				st.Earlier = slices.Clone(st.Earlier[len(st.Earlier)-maxEarlierKept:])
			}
		}
		return st
	}

	if rec.Actor == Actor && !ts.IsZero() && ts.After(st.attemptLast) {
		st.attemptLast = ts
	}
	switch rec.Type {
	case session.TypeRunClaimed:
		if d, ok := decode[session.RunClaimed](rec); ok && !ts.IsZero() {
			if !st.attemptStart.IsZero() {
				st.runningBefore += max(0, st.attemptLast.Sub(st.attemptStart))
			}
			st.Attempt = d.Attempt
			st.attemptStart, st.attemptLast = ts, ts
		}
	case session.TypeRunEnded:
		st.Ended = true
	case session.TypeLLMTurn:
		if d, ok := decode[session.LLMTurn](rec); ok {
			t := Turn{Seq: rec.Seq, Text: d.AssistantText, WrapUp: d.WrapUp, InputTokens: d.InputTokens, OutputTokens: d.OutputTokens}
			for _, c := range d.ToolCalls {
				t.Calls = append(t.Calls, CallExchange{ID: c.ID, Name: c.Name, Arguments: c.Arguments})
			}
			st.Turns = append(st.Turns, t)
			st.Counters.Turns++
			st.Counters.InputTokens += d.InputTokens
			st.lastTurnTokens = d.InputTokens + d.OutputTokens
			st.bytesSince = 0
		}
	case session.TypeToolResult:
		if d, ok := decode[session.ToolResultData](rec); ok {
			if ex := st.exchange(d.CallID); ex != nil {
				ex.Result, ex.ResultSeq = &d, rec.Seq
			}
			st.pending = ""
			st.bytesSince += len(rec.Data)
		}
	case session.TypeBudgetHit:
		if d, ok := decode[session.BudgetHitData](rec); ok {
			st.BudgetHit = &d
		}
	case session.TypeContextAssembled:
		if d, ok := decode[session.ContextAssembledData](rec); ok {
			st.Assembled = &d
		}
	case session.TypeCompaction:
		if d, ok := decode[session.CompactionData](rec); ok {
			st.Counters.InputTokens += d.InputTokens
			// The next estimate starts from what the compaction left (design L4).
			st.lastTurnTokens, st.bytesSince = d.TokensAfter, 0
			switch d.Kind {
			case session.CompactionSummarized:
				st.Counters.Compactions++
				if d.CoversSeq != nil {
					st.Summary = &Summary{Seq: rec.Seq, From: d.CoversSeq[0], To: d.CoversSeq[1], Text: d.Summary}
				}
			case session.CompactionCleared:
				for _, seq := range d.ClearedToolResults {
					if ex := st.resultExchange(seq); ex != nil {
						ex.Cleared = true
					}
				}
			}
		}
	}
	if rec.Type == session.TypeToolCall {
		st.bytesSince += len(rec.Data)
	}
	return st
}

// exchange finds the call a record answers: the newest turn's call with this
// ID. It is nil when no turn announced the call.
func (s *State) exchange(callID string) *CallExchange {
	for i := len(s.Turns) - 1; i >= 0; i-- {
		for j := range s.Turns[i].Calls {
			if s.Turns[i].Calls[j].ID == callID {
				return &s.Turns[i].Calls[j]
			}
		}
	}
	return nil
}

// resultExchange finds the call whose tool_result has this seq.
func (s *State) resultExchange(seq uint64) *CallExchange {
	for i := len(s.Turns) - 1; i >= 0; i-- {
		for j := range s.Turns[i].Calls {
			if c := &s.Turns[i].Calls[j]; c.Result != nil && c.ResultSeq == seq {
				return c
			}
		}
	}
	return nil
}

// applyAttribution unions a tool_call's namespaces into the session's.
func applyAttribution(st State, d session.ToolCallData) State {
	for _, ns := range d.Namespaces {
		i := sort.SearchStrings(st.Namespaces, ns)
		if i == len(st.Namespaces) || st.Namespaces[i] != ns {
			st.Namespaces = slices.Insert(st.Namespaces, i, ns)
		}
	}
	st.ClusterWide = st.ClusterWide || d.ClusterWide
	return st
}

func decode[T any](rec session.Record) (T, bool) {
	var v T
	err := json.Unmarshal(rec.Data, &v)
	return v, err == nil
}

// Elapsed is the time the run has spent Running (harness §4.7.3): every
// earlier attempt from its claim to its last agent record, and the current
// attempt from its claim to now. The gap between a lost lease and the next
// claim is in neither.
func (s State) Elapsed(now time.Time) time.Duration {
	d := s.runningBefore
	if !s.attemptStart.IsZero() {
		d += max(0, now.Sub(s.attemptStart))
	}
	return d
}

// isReadRoleProposal recognises an Api proposal whose one request patches the
// kaddie-agent-read ClusterRole (base §5.4.3), for a proposal_created record no
// tool call announced, such as one recorded by resume reconciliation.
func isReadRoleProposal(spec json.RawMessage) bool {
	var p struct {
		Type string `json:"type"`
		API  struct {
			Requests []struct {
				Resource string `json:"resource"`
				Name     string `json:"name"`
			} `json:"requests"`
		} `json:"api"`
	}
	if json.Unmarshal(spec, &p) != nil || p.Type != "Api" || len(p.API.Requests) != 1 {
		return false
	}
	r := p.API.Requests[0]
	return r.Resource == "clusterroles" && r.Name == "kaddie-agent-read"
}
