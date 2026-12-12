package propose_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

// toolsEngine is the engine of kaddie-tools: the findings propose returns for
// a draft. A proposal propose would create has none. A refusal for findings,
// for risk or for a broken format, carries them in its details. Anything else
// is a failure of the engine.
func toolsEngine(t *testing.T) conformance.Engine {
	return conformance.Engine{
		Static: func(p *v1alpha1.SREProposal) []proposal.Finding {
			r := newRig(t)
			args, err := json.Marshal(map[string]any{
				"requests":      p.Spec.API.Requests,
				"justification": "a conformance vector",
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.tools["propose"].Handle(context.Background(), catalog.Call{Session: "ses", Run: "run", Args: args})
			var e *api.Error
			switch {
			case err == nil:
				return nil
			case errors.As(err, &e) && (e.Reason == api.ReasonRiskExplanationRequired || e.Reason == api.ReasonInvalidArguments) && e.Details["findings"] != nil:
				return e.Details["findings"].([]proposal.Finding)
			}
			t.Fatalf("propose neither created the proposal nor reported findings: %v", err)
			return nil
		},
	}
}

// T16, kaddie-tools side: the shared vectors give the same findings through
// propose as through pkg/proposal. kaddie-tools always creates in
// kaddie-system and only Api proposals, so the vectors about another
// namespace, a Git block or more evidence than its input allows, and the exact
// ones (the executor's), are the other consumers' to run.
func TestT16_ConformanceVectorsThroughPropose(t *testing.T) {
	vectors, err := conformance.Load("../../../test/conformance/proposal")
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, v := range vectors {
		if v.Proposal.Namespace != "kaddie-system" || v.Proposal.Spec.Type != v1alpha1.ProposalTypeAPI || v.Proposal.Spec.API == nil || len(v.Observed) > 0 ||
			v.Proposal.Spec.Git != nil || len(v.Proposal.Spec.Evidence) > 20 {
			continue
		}
		ran++
		t.Run(v.Name, func(t *testing.T) {
			for _, d := range conformance.Check(v, toolsEngine(t)) {
				t.Error(d)
			}
		})
	}
	if ran < 50 {
		t.Fatalf("only %d vectors ran: the corpus has %d", ran, len(vectors))
	}
}
