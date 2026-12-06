package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/tools/api"
)

// The propose relay (harness §4.3, §4.4; T5.5 agent side). kaddie-tools
// creates the SREProposal; the agent enforces the per-run caps before it
// calls, and records the proposal_created copy with the call that made it.

// ProposalBudgetReason labels a proposal the cap refused, next to the reasons
// kaddie-tools returns (kaddie_agent_proposals_refused_total{reason}).
const ProposalBudgetReason = "ProposalBudget"

// proposalCapRefusal is what the model is told when the run's proposal budget
// is spent. Nothing is called: the budget is per run, so a later run of the
// session can propose again.
func proposalCapRefusal(b Budgets, read bool) string {
	kind, limit := "proposals", b.MaxProposals
	if read {
		kind, limit = "read proposals", b.MaxReadProposals
	}
	return fmt.Sprintf("This run has already created its limit of %d %s, so this call was not run. The proposals already created stay open for the human to review. A later run of this session can propose again.", limit, kind)
}

// proposalAck is a proposal tool's result as the model and the session record
// see it. The spec is the model's own draft and is stored in the
// proposal_created record, so the result carries only what the model needs to
// refer to the proposal.
type proposalAck struct {
	Name    string `json:"name"`
	UID     string `json:"uid"`
	Message string `json:"message"`
}

func ackContent(name, uid, message string) string {
	b, _ := json.Marshal(proposalAck{Name: name, UID: uid, Message: message})
	return string(b)
}

// lostAnswerMessage is the result of a propose call whose answer the agent
// never got, though kaddie-tools had created the proposal.
const lostAnswerMessage = "This proposal was created, but the answer was lost on the way back, so its record was written from the cluster. A human now reviews it."

// reconcileProposal answers a propose call that failed in transport, or whose
// retry kaddie-tools refused as a Duplicate: kaddie-tools may have created the
// proposal before the first answer was lost. It reads the run's proposals and,
// when one has no record, returns it as the call's result with its
// proposal_created record, so the proposal is recorded and counted against the
// cap as resume does (harness §4.4, §4.7.2 step 3). ok is false when there is
// nothing to reconcile or the run's proposals could not be read; the call's own
// error then stands. halted is a Halted answer to the read.
func (r *Run) reconcileProposal(ctx context.Context, cerr error) (res session.ToolResultData, recs []Rec, ok bool, halted error) {
	var apiErr *api.Error
	if errors.As(cerr, &apiErr) && apiErr.Reason != api.ReasonDuplicate {
		return res, nil, false, nil
	}
	views, err := r.runProposals(ctx)
	if err != nil {
		return res, nil, false, haltedAnswer(err)
	}
	unrecorded := unrecordedProposals(r.st.Created, views)
	if len(unrecorded) == 0 {
		return res, nil, false, nil
	}
	for _, v := range unrecorded {
		recs = append(recs, Rec{Type: session.TypeProposalCreated, Data: createdFrom(v)})
	}
	first := unrecorded[0]
	return session.ToolResultData{Outcome: session.ToolOutcomeOk, Content: ackContent(first.Name, first.UID, lostAnswerMessage)}, recs, true, nil
}

// proposalRecords turns a successful proposal call into its tool_result and
// the proposal_created record that goes between tool_call and tool_result, so
// Apply counts the proposal against the budget of the tool that made it. A
// result that doesn't parse is still a created proposal: it is passed on as
// it came, with no copy, and resume's reconciliation records the copy from
// the live object.
func proposalRecords(out api.CallResult) (session.ToolResultData, []Rec) {
	var pc api.ProposalCreated
	if err := json.Unmarshal([]byte(out.Content), &pc); err != nil || pc.Name == "" {
		return session.ToolResultData{Outcome: session.ToolOutcomeOk, Content: out.Content, Truncated: out.Truncated, OmittedBytes: out.OmittedBytes}, nil
	}
	res := session.ToolResultData{Outcome: session.ToolOutcomeOk, Content: ackContent(pc.Name, pc.UID, pc.Message)}
	return res, []Rec{{Type: session.TypeProposalCreated, Data: session.ProposalCreatedData{
		Name: pc.Name, UID: pc.UID, Spec: pc.Spec, Evidence: nonNilObjects(pc.Evidence),
	}}}
}
