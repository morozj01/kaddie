package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/tools/api"
)

// Resume of an interrupted run (harness §4.7.2, T5.7).
//
// Run has already folded every record of the session, so the counters, the
// context view and the wall-clock total (State.Elapsed) are rebuilt. Resume
// adds only what the records lack: the proposals the API server accepted
// without a record, and an answer to every tool call the dead attempt left
// open. It keeps nothing in memory beyond the attempt, and what it learns is
// written to the run_resumed record.

// interruptedMessage tells the model a propose call has no outcome. The harness never
// submits a proposal on its own, so the model decides whether to try again.
const interruptedMessage = "The agent restarted while this call was running, and no proposal was created for it. Call the proposal tool again if you still want to propose."

// reconciledMessage is the result of a propose call that the API server
// accepted before the agent restarted.
const reconciledMessage = "This proposal was created before the agent restarted, and its record was written when the run resumed. A human now reviews it."

// Resume is the Deps.Resume the agent uses: it continues a run claimed with
// attempt > 1. An error abandons the attempt without ending the run; its lease
// expires and kaddie-sessions resumes it again, up to maxAttempts.
func Resume(ctx context.Context, r *Run) error {
	rep := session.RunResumedData{
		Attempt: r.claim.Attempt, Reason: session.ReasonLeaseLost, ResumedFromSeq: r.st.LastSeq,
		ReconciledProposals: []string{}, ReexecutedToolCalls: []string{}, InterruptedToolCalls: []string{},
	}

	views, err := r.runProposals(ctx)
	if err != nil {
		return fmt.Errorf("reading the run's proposals to reconcile them: %w", err)
	}
	unrecorded := unrecordedProposals(r.st.Created, views)

	var calls []CallExchange
	var wrap bool
	if t := r.lastTurn(); t != nil {
		wrap = t.WrapUp
		calls = slices.DeleteFunc(slices.Clone(t.Calls), func(c CallExchange) bool { return c.Result != nil })
	}

	// Calls run one after another, so the proposal an agent died holding came
	// from the first open call, and a proposal call that was never reached
	// has none. Pairing in order covers both. A wrap-up refuses proposal
	// calls, so none of its calls created one.
	paired := map[string]api.ProposalView{}
	for _, c := range calls {
		if is, _ := proposalTool(c.Name); is && !wrap && len(unrecorded) > 0 {
			paired[c.ID], unrecorded = unrecorded[0], unrecorded[1:]
		}
	}
	if len(unrecorded) > 0 {
		recs := make([]Rec, len(unrecorded))
		for i, v := range unrecorded {
			recs[i] = Rec{Type: session.TypeProposalCreated, Data: createdFrom(v)}
			rep.ReconciledProposals = append(rep.ReconciledProposals, v.Name)
		}
		if err := r.Append(ctx, recs...); err != nil {
			return err
		}
	}

	for _, c := range calls {
		ref := session.ToolCallRef{ID: c.ID, Name: c.Name, Arguments: c.Arguments}
		if is, _ := proposalTool(c.Name); is && !wrap {
			if v, ok := paired[c.ID]; ok {
				res := session.ToolResultData{Outcome: session.ToolOutcomeOk, Content: ackContent(v.Name, v.UID, reconciledMessage)}
				if err := r.appendResolved(ctx, ref, res, Rec{Type: session.TypeProposalCreated, Data: createdFrom(v)}); err != nil {
					return err
				}
				rep.ReconciledProposals = append(rep.ReconciledProposals, v.Name)
				continue
			}
			res := session.ToolResultData{Outcome: session.ToolOutcomeInterrupted, Error: interruptedMessage}
			if err := r.appendResolved(ctx, ref, res); err != nil {
				return err
			}
			rep.InterruptedToolCalls = append(rep.InterruptedToolCalls, c.ID)
			continue
		}
		// Read tools run again: they only read, and current state is what the
		// model should see. update_case_file is re-applied; the whole document
		// and its record are one batch, so it is idempotent.
		if err := r.callTool(ctx, ref, wrap); err != nil {
			return err
		}
		rep.ReexecutedToolCalls = append(rep.ReexecutedToolCalls, c.ID)
	}

	r.log.Info("run resumed", "attempt", rep.Attempt, "resumedFromSeq", rep.ResumedFromSeq,
		"reconciledProposals", strings.Join(rep.ReconciledProposals, ","),
		"reexecutedToolCalls", len(rep.ReexecutedToolCalls), "interruptedToolCalls", len(rep.InterruptedToolCalls))
	return r.Append(ctx, Rec{Type: session.TypeRunResumed, Data: rep})
}

// runProposals are the proposals kaddie-tools holds for this run.
func (r *Run) runProposals(ctx context.Context) (views []api.ProposalView, err error) {
	err = r.retryTools(ctx, func() error {
		p, err := r.a.Tools.RunProposals(ctx, r.ids)
		views = p.Items
		return err
	})
	return views, err
}

// appendResolved records a call the agent did not run again: its tool_call,
// any records that belong between, and its tool_result, in one batch.
func (r *Run) appendResolved(ctx context.Context, c session.ToolCallRef, res session.ToolResultData, extra ...Rec) error {
	call := newCallData(c)
	metricTool := "unknown"
	if e := r.idx.byName[c.Name]; e != nil {
		metricTool = c.Name
		if e.display != "" {
			call.Tool, call.Source = e.display, e.source
		}
	}
	res.CallID, res.Tool = c.ID, call.Tool
	res.Bytes = len(res.Content) + len(res.Error)
	r.a.Metrics.tool(metricTool, res.Outcome)
	recs := append([]Rec{{Type: session.TypeToolCall, Data: call}}, extra...)
	return r.Append(ctx, append(recs, Rec{Type: session.TypeToolResult, Data: res})...)
}

// unrecordedProposals are the live proposals of the run that no
// proposal_created record names, oldest first.
func unrecordedProposals(created []Created, live []api.ProposalView) []api.ProposalView {
	known := make(map[string]bool, len(created))
	for _, c := range created {
		known[c.UID] = true
	}
	var out []api.ProposalView
	for _, v := range live {
		if !known[v.UID] {
			out = append(out, v)
		}
	}
	slices.SortStableFunc(out, func(a, b api.ProposalView) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// createdFrom is the session's copy of a live proposal: its spec is what the
// agent itself submitted (harness §4.7.2 step 3).
func createdFrom(v api.ProposalView) session.ProposalCreatedData {
	var s struct {
		Evidence []session.ObjectRef `json:"evidence"`
	}
	_ = json.Unmarshal(v.Spec, &s)
	evidence := []session.ObjectRef{}
	for _, o := range s.Evidence {
		if o.Kind != "" && o.Name != "" {
			evidence = append(evidence, o)
		}
	}
	return session.ProposalCreatedData{Name: v.Name, UID: v.UID, Spec: v.Spec, Evidence: evidence}
}
