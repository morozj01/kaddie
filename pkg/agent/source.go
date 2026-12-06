package agent

import (
	"encoding/json"

	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/prompts"
)

// RunSource picks the run instructions of Appendix B.2 for a run: what the
// newest message or signal of the session is. A person's message is `human`.
// A signal is `proposal-outcome` when its trigger is that shipped trigger or
// it watches sreproposals, `webhook` when it carries a payload, `watch` when it
// names an object, and `schedule` otherwise (harness §7.7). A session with no
// input yet falls back to the claim's source.
func RunSource(st State, claim session.Source) string {
	if n := len(st.Inputs); n > 0 {
		in := st.Inputs[n-1]
		if in.Type == session.TypeMessage {
			return prompts.SourceHuman
		}
		return signalSource(in.Data)
	}
	if claim == session.SourceHuman {
		return prompts.SourceHuman
	}
	return prompts.SourceSchedule
}

func signalSource(data json.RawMessage) string {
	var s struct {
		Trigger string `json:"trigger"`
		Object  *struct {
			Resource string `json:"resource"`
		} `json:"object"`
		Payload     json.RawMessage `json:"payload"`
		BodyOmitted bool            `json:"bodyOmitted"`
	}
	_ = json.Unmarshal(data, &s)
	switch {
	case s.Trigger == "proposal-outcome" || (s.Object != nil && s.Object.Resource == "sreproposals"):
		return prompts.SourceProposalOutcome
	case len(s.Payload) > 0 || s.BodyOmitted:
		return prompts.SourceWebhook
	case s.Object != nil:
		return prompts.SourceWatch
	}
	return prompts.SourceSchedule
}
