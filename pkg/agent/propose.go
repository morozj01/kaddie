package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/tools/api"
)

const ProposalBudgetReason = "ProposalBudget"

func proposalCapRefusal(b Budgets, k ProposalKind) string {
	kind, limit := "proposals", b.MaxProposals
	if k == ReadProposal {
		kind, limit = "read proposals", b.MaxReadProposals
	}
	return fmt.Sprintf("This run has already created its limit of %d %s, so this call was not run. The proposals already created stay open for the human to review. A later run of this session can propose again.", limit, kind)
}

type proposalAck struct {
	Name    string `json:"name"`
	UID     string `json:"uid"`
	Message string `json:"message"`
}

func ackContent(name, uid, message string) string {
	b, _ := json.Marshal(proposalAck{Name: name, UID: uid, Message: message})
	return string(b)
}

const lostAnswerMessage = "This proposal was created, but the answer was lost on the way back, so its record was written from the cluster. A human now reviews it."

// reconcileProposal looks, after a failed proposal call, for proposals of
// this run that have no record: the call may have created one and lost the
// answer. It found them when extra is not empty; otherwise only halted can
// be set.
func (r *Run) reconcileProposal(ctx context.Context, cerr error) toolOutcome {
	var apiErr *api.Error
	if errors.As(cerr, &apiErr) && apiErr.Reason != api.ReasonDuplicate {
		return toolOutcome{}
	}
	views, err := r.runProposals(ctx)
	if err != nil {
		return toolOutcome{halted: haltedAnswer(err)}
	}
	unrecorded := unrecordedProposals(r.st.Created, views)
	if len(unrecorded) == 0 {
		return toolOutcome{}
	}
	recs := make([]Rec, 0, len(unrecorded))
	for _, v := range unrecorded {
		recs = append(recs, Rec{Type: session.TypeProposalCreated, Data: createdFrom(v)})
	}
	first := unrecorded[0]
	return toolOutcome{res: session.ToolResultData{Outcome: session.ToolOutcomeOk, Content: ackContent(first.Name, first.UID, lostAnswerMessage)}, extra: recs}
}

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
