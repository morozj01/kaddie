package exec

import (
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

func uiEngine() conformance.Engine {
	schemas := schema.Vendored()
	return conformance.Engine{
		Static: func(p *v1alpha1.SREProposal) []proposal.Finding { return staticFindings(p, schemas) },
		Exact: func(p *v1alpha1.SREProposal, observed []proposal.Observed) []proposal.Finding {
			var out []proposal.Finding
			for _, fs := range exactFindings(p, observed, schemas) {
				out = append(out, fs...)
			}
			return out
		},
	}
}

func TestT16_ConformanceVectorsThroughUIExec(t *testing.T) {
	vectors, err := conformance.Load("../../../test/conformance/proposal")
	if err != nil {
		t.Fatal(err)
	}
	ran, exact := 0, 0
	for _, v := range vectors {
		if v.Proposal.Spec.Type != v1alpha1.ProposalTypeAPI || v.Proposal.Spec.API == nil {
			continue
		}
		ran++
		if len(v.Observed) > 0 {
			exact++
		}
		t.Run(v.Name, func(t *testing.T) {
			for _, d := range conformance.Check(v, uiEngine()) {
				t.Error(d)
			}
		})
	}
	if ran < 50 || exact < 5 {
		t.Fatalf("only %d vectors ran, %d of them exact: the corpus has %d", ran, exact, len(vectors))
	}
}
