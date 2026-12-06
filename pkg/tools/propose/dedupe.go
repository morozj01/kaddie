package propose

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/morozj01/kaddie/pkg/apis/v1alpha1"
	"github.com/morozj01/kaddie/pkg/canonicaljson"
	"github.com/morozj01/kaddie/pkg/tools/api"
)

// LabelContentHash is the lookup index of the duplicate check (kaddie-tools
// tab §12.4). Anyone with update rights can edit a label, so the check
// recomputes the hash from each candidate's spec and never trusts the label.
const LabelContentHash = "kaddie.org/content-hash"

// hashLen is a label value's length limit.
const hashLen = 63

// State is where a proposal stands, from its status (base §4.1, §5.3).
type State string

const (
	// StateOpen: no outcome yet. For Git that includes an approved proposal
	// waiting for its PR and a PR that is still open.
	StateOpen State = "Open"
	// StateExpired: open, and past proposals.expirySeconds.
	StateExpired State = "Expired"
	// StateExecuted, StatePartiallyExecuted and StateFailed are Api outcomes
	// of an execution. None of them is a human declining.
	StateExecuted          State = "Executed"
	StatePartiallyExecuted State = "PartiallyExecuted"
	StateFailed            State = "Failed"
	// StateDismissed: a human dismissed it in kaddie-ui.
	StateDismissed State = "Dismissed"
	// StateMerged is a Git proposal whose PR merged.
	StateMerged State = "Merged"
	// StateReviewerClosed is a Git proposal whose PR was closed unmerged.
	StateReviewerClosed State = "ReviewerClosed"
	// StatePushFailed: kaddie-git-writer couldn't push the approved edits. No
	// PR exists and no human declined, so a redraft is welcome (plan T5.5).
	StatePushFailed State = "PushFailed"
)

// StateOf classifies p. A recorded outcome wins over expiry.
func StateOf(p *v1alpha1.SREProposal, expiry time.Duration, now time.Time) State {
	st := p.Status
	switch p.Spec.Type {
	case v1alpha1.ProposalTypeGit:
		switch {
		case st.Approval != nil && st.Approval.Phase == v1alpha1.ApprovalPhaseDismissed:
			return StateDismissed
		case st.PR != nil && st.PR.State == v1alpha1.PRStateMerged:
			return StateMerged
		case st.PR != nil && st.PR.State == v1alpha1.PRStateClosed:
			return StateReviewerClosed
		case st.PushFailure != nil:
			return StatePushFailed
		}
	default:
		if e := st.Execution; e != nil && e.Phase != "" {
			switch string(e.Phase) {
			case "Executed":
				return StateExecuted
			case "PartiallyExecuted":
				return StatePartiallyExecuted
			case "Dismissed":
				return StateDismissed
			}
			return StateFailed
		}
	}
	if expiry > 0 && !now.Before(p.CreationTimestamp.Add(expiry)) {
		return StateExpired
	}
	return StateOpen
}

// blocksRedraft is the duplicate rule: an identical proposal is refused while
// one is open (a person has yet to decide) or a person declined it.
func (s State) blocksRedraft() bool {
	return s == StateOpen || s == StateDismissed || s == StateReviewerClosed
}

// declined says a human turned the proposal down.
func (s State) declined() bool { return s == StateDismissed || s == StateReviewerClosed }

// ContentHash is the label value of a spec: sha256 over the canonical JSON of
// the spec's type and its api or git block, as hex cut to 63 characters. It
// leaves out what the model words freely (justification, riskExplanation,
// evidence) and the correlation IDs, so a redraft with other words, or from
// another run, is the same proposal. A request body is normalised as JSON, so
// key order and whitespace don't make a proposal new.
func ContentHash(spec *v1alpha1.SREProposalSpec) (string, error) {
	norm := struct {
		Type v1alpha1.ProposalType `json:"type"`
		API  *v1alpha1.APIProposal `json:"api,omitempty"`
		Git  *v1alpha1.GitProposal `json:"git,omitempty"`
	}{Type: spec.Type, Git: spec.Git}
	if spec.API != nil {
		norm.API = &v1alpha1.APIProposal{Requests: make([]v1alpha1.APIRequest, len(spec.API.Requests))}
		for i, r := range spec.API.Requests {
			if canon, err := canonicaljson.Transform([]byte(r.Body)); err == nil {
				r.Body = string(canon)
			}
			norm.API.Requests[i] = r
		}
	}
	b, err := canonicaljson.Marshal(norm)
	if err != nil {
		return "", fmt.Errorf("content hash: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:hashLen], nil
}

// duplicate is an existing proposal that makes a new one pointless.
type duplicate struct {
	Name  string
	State State
}

// findDuplicate lists the proposals labelled with spec's hash and returns the
// first, oldest first, that still blocks a redraft and really has the same
// content. List-then-create: two calls racing through different replicas can
// both pass (harness §8.1), which is accepted.
func findDuplicate(ctx context.Context, c client.Reader, namespace, hash string, expiry time.Duration, now time.Time) (*duplicate, error) {
	var list v1alpha1.SREProposalList
	if err := c.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabels{LabelContentHash: hash}); err != nil {
		return nil, err
	}
	var found *duplicate
	var foundAt time.Time
	for i := range list.Items {
		p := &list.Items[i]
		if got, err := ContentHash(&p.Spec); err != nil || got != hash {
			continue
		}
		state := StateOf(p, expiry, now)
		if !state.blocksRedraft() {
			continue
		}
		if at := p.CreationTimestamp.Time; found == nil || at.Before(foundAt) || at.Equal(foundAt) && p.Name < found.Name {
			found, foundAt = &duplicate{Name: p.Name, State: state}, at
		}
	}
	return found, nil
}

// refuse is the Duplicate error: the existing name, and what a person did.
func (d *duplicate) refuse() *api.Error {
	msg := fmt.Sprintf("an identical proposal already exists: %s, which is %s. A person decides on it; do not resubmit it.", d.Name, d.State)
	if d.State.declined() {
		msg = fmt.Sprintf("an identical proposal already exists: %s, which a person declined (%s). Do not propose the same change again; draft a different one only if you have new evidence.", d.Name, d.State)
	}
	e := api.NewError(api.ReasonDuplicate, msg)
	e.Details = map[string]any{"existing": d.Name, "state": string(d.State)}
	return e
}
