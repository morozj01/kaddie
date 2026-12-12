package exec

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const (
	skippedMessage         = "Skipped: an earlier request failed"
	newRiskFindingPrefix   = "NewRiskFinding: "
	dryRunFailedPrefix     = "DryRunFailed: "
	apiTypeLabel           = "Api"
	executeConfirmedAction = "Execute"
)

func (e *Engine) execute(w http.ResponseWriter, r *http.Request) {
	var req ExecuteRequest
	name, s, ok := e.begin(w, r)
	if !ok || !readBody(w, r, &req) {
		return
	}
	if req.UID == "" || req.ResourceVersion == "" || req.PreviewHash == "" {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "uid, resourceVersion and previewHash are required")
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
	if s, err = s.withProposalAgent(string(p.UID)); err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	cfg, err := s.kube.getConfig(ctx)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	pv, err := e.limited(ctx, func() (*Preview, error) { return s.buildPreview(ctx, p, cfg) })
	if err != nil {
		e.fail(w, r, err, server.CodePreviewUnavailable)
		return
	}

	switch v, refusals := decideExecute(req, pv); v {
	case verdictRefused:
		e.refuse(r, refusals)
		server.WriteJSON(w, ExecuteResponse{Result: ResultRefused, Refusals: refusals})
		return
	case verdictChanged:
		if e.d.Metrics != nil {
			e.d.Metrics.ExecutionHashMismatch.Inc()
		}
		server.Annotate(r).Reason = ResultChanged
		e.d.Log.Info("execute: preview changed, nothing written", "proposal", name, "proposalUID", pv.UID, "previewHash", pv.PreviewHash)
		server.WriteJSON(w, ExecuteResponse{Result: ResultChanged, Preview: pv})
		return
	}
	if pv.HighRisk && e.d.Metrics != nil {
		e.d.Metrics.HighRiskConfirmation.WithLabelValues(apiTypeLabel, executeConfirmedAction).Inc()
	}

	wctx := context.WithoutCancel(ctx)
	results := s.send(wctx, e.d.Log, name, p, pv)
	phase := phaseOf(results)
	recorded := true
	resp := ExecuteResponse{Result: ResultExecuted, Phase: phase, Results: results, StatusRecorded: &recorded}
	exec := executionStatus(phase, user, e.now(), results)
	if err := s.kube.recordExecution(wctx, p, exec); err != nil {
		recorded = false
		resp.StatusError = truncate("status.execution was not recorded: "+err.Error(), 300)
		e.d.Log.Error("execute: the outcome was not recorded", "proposal", name, "proposalUID", pv.UID, "phase", phase, "error", err.Error())
	}
	if e.d.Metrics != nil {
		e.d.Metrics.Executions.WithLabelValues(apiTypeLabel, phase).Inc()
	}
	server.WriteJSON(w, resp)
}

func (e *Engine) refuse(r *http.Request, refusals []Refusal) {
	if len(refusals) > 0 {
		server.Annotate(r).Reason = refusals[0].Reason
	}
	if e.d.Metrics == nil {
		return
	}
	seen := map[string]bool{}
	for _, f := range refusals {
		if !seen[f.Reason] {
			seen[f.Reason] = true
			e.d.Metrics.ExecutionRefused.WithLabelValues(f.Reason).Inc()
		}
	}
}

func (s *session) send(ctx context.Context, log *slog.Logger, name string, p *v1alpha1.SREProposal, pv *Preview) []RequestResult {
	reqs := p.Spec.API.Requests
	results := make([]RequestResult, 0, len(reqs))
	stopped := false
	for i, rq := range reqs {
		res, status := RequestResult{Index: i, Outcome: outcomeSkipped, Message: skippedMessage}, 0
		if !stopped {
			res, status = s.sendOne(ctx, p, pv, i, rq.RequestFields)
			stopped = res.Outcome != outcomeSucceeded
		}
		results = append(results, res)
		log.Info("execute request", "proposal", name, "proposalUID", pv.UID, "previewHash", pv.PreviewHash,
			"index", i, "outcome", res.Outcome, "apiStatus", status)
	}
	return results
}

func (s *session) sendOne(ctx context.Context, p *v1alpha1.SREProposal, pv *Preview, i int, req v1alpha1.RequestFields) (RequestResult, int) {
	fail := func(msg string) RequestResult {
		return RequestResult{Index: i, Outcome: outcomeFailed, Message: truncate(msg, maxMessage)}
	}
	if isDependent(pv, i) {
		rp, obs, err := s.previewRequest(ctx, i, req)
		switch {
		case err != nil:
			return fail(dryRunFailedPrefix + "the dry run could not be repeated: " + cleanMessage(err.Error())), 0
		case !rp.DryRun.OK:
			return fail(dryRunFailedPrefix + rp.DryRun.Message), rp.DryRun.Status
		}
		if nf := newFindings(pv.Reasons, exactFindings(p, []proposal.Observed{*obs}, s.schemas)[i]); len(nf) > 0 {
			return fail(newRiskFindingPrefix + nf[0].Explanation), rp.DryRun.Status
		}
	}

	var body []byte
	if req.Verb != v1alpha1.RequestVerbDelete {
		body = []byte(req.Body)
	}
	r, err := s.kube.do(ctx, httpMethod(req.Verb), callPath(req), nil, contentTypeOf(req), body)
	switch {
	case errors.Is(err, errUnauthenticated):
		return fail("the kube-apiserver no longer accepts the token; the request was not applied"), http.StatusUnauthorized
	case err != nil:
		return fail("no answer from the kube-apiserver, so the request may or may not have been applied"), 0
	case r.ok():
		return RequestResult{Index: i, Outcome: outcomeSucceeded}, r.status
	}
	code, _, msg := statusFailure(r)
	return fail(cleanMessage(msg)), code
}

func isDependent(pv *Preview, i int) bool {
	return i > 0 && !pv.Requests[i].DryRun.OK
}

func executionStatus(phase, user string, at time.Time, results []RequestResult) v1alpha1.ExecutionStatus {
	when := metav1.NewTime(at)
	out := v1alpha1.ExecutionStatus{Phase: v1alpha1.ExecutionPhase(phase), ActedBy: user, ActedAt: &when}
	for _, r := range results {
		idx := int64(r.Index)
		out.Results = append(out.Results, v1alpha1.RequestResult{Index: &idx, Outcome: v1alpha1.RequestOutcome(r.Outcome), Message: r.Message})
	}
	return out
}
