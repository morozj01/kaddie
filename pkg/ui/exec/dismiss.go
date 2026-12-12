package exec

import (
	"context"
	"net/http"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const dismissedPhase = "Dismissed"

func (e *Engine) dismiss(w http.ResponseWriter, r *http.Request) {
	var req DismissRequest
	name, s, ok := e.begin(w, r)
	if !ok || !readBody(w, r, &req) {
		return
	}
	if req.UID == "" {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "uid is required")
		return
	}
	ctx := r.Context()
	user, err := s.kube.whoami(ctx)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	server.Annotate(r).User = user
	p, err := s.kube.getProposal(ctx, name)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	if string(p.UID) != req.UID {
		server.WriteError(w, r, http.StatusNotFound, server.CodeNotFound, "no such proposal: it was replaced")
		return
	}
	if s, err = s.withProposalAgent(req.UID); err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	cfg, err := s.kube.getConfig(ctx)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	if refusals := dismissRefusals(cfg, p, e.expiry(), e.now()); len(refusals) > 0 {
		server.Annotate(r).Reason = refusals[0].Reason
		server.WriteJSON(w, DismissResponse{Result: ResultRefused, Refusals: refusals})
		return
	}

	wctx := context.WithoutCancel(ctx)
	exec := executionStatus(dismissedPhase, user, e.now(), nil)
	if err := s.kube.recordExecution(wctx, p, exec); err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	if e.d.Metrics != nil {
		e.d.Metrics.Executions.WithLabelValues(apiTypeLabel, dismissedPhase).Inc()
	}
	server.WriteJSON(w, DismissResponse{Result: ResultDismissed})
}

func dismissRefusals(cfg *v1alpha1.SREConfig, p *v1alpha1.SREProposal, expiry time.Duration, now time.Time) []Refusal {
	var out []Refusal
	for _, r := range proposal.CanAct(cfg, p, expiry, now) {
		if r.Reason != proposal.ExecutionPaused {
			out = append(out, Refusal{Reason: string(r.Reason), Explanation: r.Explanation})
		}
	}
	if p.Spec.Type != v1alpha1.ProposalTypeAPI {
		out = append(out, gitRefusal())
	}
	return out
}
