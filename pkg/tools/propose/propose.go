// Package propose serves the proposal tools of kaddie-tools (base §6.1, §6.2,
// §10.1, §10.2; kaddie-tools tab §12.4): propose, which checks a drafted Api
// proposal and creates the SREProposal, and get_proposal, which reads one back
// with its outcome. kaddie-tools is the only identity that can create a
// proposal (base §5.1), so the checks here can't be skipped by the agent.
//
// propose runs, in this order:
//  1. A live read of SREConfig/default, never the kill-switch cache: a missing
//     or Halted config refuses; api.enabled false refuses an Api proposal
//     except the single patch of kaddie-agent-read.
//  2. pkg/proposal.EvaluateStatic. A finding is never a refusal by itself: the
//     call must carry a riskExplanation that names every finding's reason
//     (see unaddressed).
//  3. The duplicate check against open and declined proposals (dedupe.go).
//  4. The create, with generateName proposal-, the session and run from the
//     call's headers, and an API-server rejection returned at once.
package propose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/morozj01/kaddie/pkg/apis/v1alpha1"
	"github.com/morozj01/kaddie/pkg/proposal"
	"github.com/morozj01/kaddie/pkg/proposal/schema"
	"github.com/morozj01/kaddie/pkg/session"
	"github.com/morozj01/kaddie/pkg/tools/api"
	"github.com/morozj01/kaddie/pkg/tools/attribution"
	"github.com/morozj01/kaddie/pkg/tools/catalog"
)

// Cluster is kaddie-tools' own identity as the proposal tools use it. Its
// reads must be live: an informer-backed reader would answer the SREConfig
// and the duplicate check from a cache.
type Cluster interface {
	client.Reader
	client.Writer
}

// Deps are what the proposal tools need.
type Deps struct {
	Cluster   Cluster
	Namespace string
	// Redactor redacts what get_proposal returns.
	Redactor Redactor
	// Schemas resolves object schemas for EvaluateStatic's field rules.
	Schemas schema.Provider
	// Expiry is proposals.expirySeconds; zero means never. A proposal past it
	// no longer counts as open for the duplicate check.
	Expiry time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

const (
	contentJSON = "application/json"

	// generateName is base §4.1's.
	generateName = "proposal-"

	proposeDescription = "Draft a change for a person to review. `requests` is 1 to 20 Kubernetes API requests " +
		"(create, patch or delete; never update) that a person executes, in order, only after reviewing them in kaddie-ui. " +
		"`body` is the exact JSON of the object (create) or the patch document (patch), as a string. " +
		"Nothing runs now, and after a successful call there is no further automated verdict to wait for. " +
		"A proposal that touches a built-in protection or holds a `<redacted:` placeholder is flagged high risk. " +
		"It is not refused for that, but the call is refused until `riskExplanation` names each flagged reason code " +
		"and says, for each, why the change can't be avoided and which lower-risk alternatives you ruled out. " +
		"A proposal identical to one that is open, or that a person dismissed, is refused as a duplicate: don't resubmit it. " +
		"Session and run are recorded by kaddie-tools."

	getProposalDescription = "Return one proposal by name, redacted, with its outcome: Open, Executed, PartiallyExecuted, " +
		"Failed, Dismissed (a person declined it), Expired, or for a Git proposal Merged, ReviewerClosed or PushFailed. " +
		"The status holds who acted and what each request did."

	nameFragment = `"type":"string","minLength":1,"maxLength":253`
)

// Patterns for a request's address. They mirror proposal's addressOf, so a
// request it would call invalid is refused here as InvalidArguments instead of
// reaching the rule engine as a request with no target. The schema compiler
// uses RE2, so a name that is neither "." nor ".." is spelled out by its
// leading dots. The patterns sit inside JSON strings, so each regexp backslash
// is doubled.
const (
	dnsLabel   = `[a-z0-9]([-a-z0-9]*[a-z0-9])?`
	dnsLabel35 = `[a-z]([-a-z0-9]*[a-z0-9])?`

	apiVersionPattern = `^(v1|` + dnsLabel + `(\\.` + dnsLabel + `)*/` + dnsLabel35 + `)$`
	segmentPattern    = `^` + dnsLabel + `$`
	optSegmentPattern = `^(` + dnsLabel + `)?$`
	namePattern       = `^([^/%.][^/%]*|\\.[^/%.][^/%]*|\\.\\.[^/%.][^/%]*|\\.\\.\\.[^/%]*)?$`
)

// Tools returns propose and get_proposal in catalog order.
func Tools(d Deps) []catalog.Builtin {
	return []catalog.Builtin{
		{
			Def: api.ToolDef{
				WireName:    "propose",
				Description: proposeDescription,
				InputSchema: json.RawMessage(`{"type":"object","properties":{` +
					`"requests":{"type":"array","minItems":1,"maxItems":20,"items":{"type":"object","additionalProperties":false,` +
					`"properties":{` +
					`"verb":{"enum":["create","patch","delete"]},` +
					`"apiVersion":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + apiVersionPattern + `","description":"group/version, or v1 for the core group"},` +
					`"resource":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + segmentPattern + `","description":"plural resource name"},` +
					`"subresource":{"type":"string","maxLength":63,"pattern":"` + optSegmentPattern + `"},` +
					`"namespace":{"type":"string","maxLength":63,"pattern":"` + optSegmentPattern + `","description":"empty for cluster-scoped resources"},` +
					`"name":{"type":"string","maxLength":253,"pattern":"` + namePattern + `","description":"required for patch and delete"},` +
					`"patchType":{"enum":["application/json-patch+json","application/merge-patch+json","application/strategic-merge-patch+json"],"description":"patch only"},` +
					`"body":{"type":"string","maxLength":65536,"description":"JSON string: the object (create) or the patch document (patch)"}},` +
					`"required":["verb","apiVersion","resource"]}},` +
					`"justification":{"type":"string","minLength":1,"maxLength":4000,"description":"Plain text: why this change fixes the problem."},` +
					`"riskExplanation":{"type":"string","maxLength":4000,"description":"Required when the proposal is flagged high risk."},` +
					`"evidence":{"type":"array","maxItems":20,"items":{"type":"object","additionalProperties":false,"properties":{` +
					`"apiGroup":{"type":"string","maxLength":253},"kind":{"type":"string","minLength":1,"maxLength":253},` +
					`"namespace":{"type":"string","maxLength":63},"name":{"type":"string","minLength":1,"maxLength":253}},` +
					`"required":["kind","name"]}}},` +
					`"required":["requests","justification"]}`),
			},
			Handle: d.propose,
			// A proposal is bounded by the request cap, not the per-call cap
			// for sources: its spec may be 256 KiB (base §4.1).
			MaxArgumentBytes: api.MaxRequestBytes,
		},
		{
			Def: api.ToolDef{
				WireName:    "get_proposal",
				Description: getProposalDescription,
				InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{` + nameFragment +
					`,"pattern":"^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$"}},"required":["name"]}`),
			},
			Handle: d.get,
		},
	}
}

type proposeArgs struct {
	Requests        []v1alpha1.APIRequest  `json:"requests"`
	Justification   string                 `json:"justification"`
	RiskExplanation string                 `json:"riskExplanation"`
	Evidence        []v1alpha1.EvidenceRef `json:"evidence"`
}

func (d Deps) propose(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a proposeArgs
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	spec := v1alpha1.SREProposalSpec{
		Type:            v1alpha1.ProposalTypeAPI,
		API:             &v1alpha1.APIProposal{Requests: a.Requests},
		Justification:   a.Justification,
		RiskExplanation: a.RiskExplanation,
		Evidence:        a.Evidence,
		// The IDs are the authenticated call's, never the arguments'.
		SessionID: c.Session,
		RunID:     c.Run,
	}
	draft := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace}, Spec: spec}

	if err := d.preCheck(ctx, draft); err != nil {
		return catalog.Result{}, err
	}
	findings := proposal.EvaluateStatic(draft, d.Schemas)
	if len(findings) > 0 {
		if missing := unaddressed(findings, a.RiskExplanation); len(missing) > 0 {
			return catalog.Result{}, riskExplanationRequired(findings, missing, a.RiskExplanation != "")
		}
	}
	hash, err := ContentHash(&spec)
	if err != nil {
		return catalog.Result{}, err
	}
	dup, err := findDuplicate(ctx, d.Cluster, d.Namespace, hash, d.Expiry, d.now())
	if err != nil {
		return catalog.Result{}, fmt.Errorf("duplicate check: %w", err)
	}
	if dup != nil {
		return catalog.Result{}, dup.refuse()
	}

	obj := &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: generateName,
			Namespace:    d.Namespace,
			Labels:       map[string]string{LabelContentHash: hash},
		},
		Spec: spec,
	}
	if err := d.Cluster.Create(ctx, obj); err != nil {
		return catalog.Result{}, createError(err)
	}
	return d.created(obj, findings)
}

// preCheck is step 1: the live SREConfig read.
func (d Deps) preCheck(ctx context.Context, p *v1alpha1.SREProposal) error {
	var cfg v1alpha1.SREConfig
	err := d.Cluster.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg)
	switch {
	case apierrors.IsNotFound(err):
		return api.NewError(api.ReasonHalted, "SREConfig/default is missing, which means Halted: no proposal was created")
	case err != nil:
		if ctx.Err() != nil {
			return err
		}
		return api.NewError(api.ReasonHalted, "SREConfig/default could not be read, which means Halted: no proposal was created")
	case cfg.Spec.Mode != v1alpha1.ModeEnabled && cfg.Spec.Mode != v1alpha1.ModeExecutionPaused:
		return api.NewError(api.ReasonHalted, "kaddie is halted: no proposal was created")
	}
	if enabled := cfg.Spec.API.Enabled; enabled != nil && !*enabled && !proposal.PatchesAgentReadRole(p) {
		return api.NewError(api.ReasonAPIProposalsDisabled,
			"api.enabled is false in SREConfig, so Api proposals aren't accepted. The only exception is a single patch of the "+
				"kaddie-agent-read ClusterRole, to ask for read access.")
	}
	return nil
}

// unaddressed returns the reason codes of findings that explanation doesn't
// name. This is the mechanical meaning of a riskExplanation "addressing each
// finding": code can't judge whether a reason is good, only that the model
// wrote one about every flagged reason, so each distinct reason code must
// appear in the text as a whole word. Whether the reasoning holds is for the
// person, who sees it next to the findings, labelled as the model's.
func unaddressed(findings []proposal.Finding, explanation string) []proposal.Reason {
	var out []proposal.Reason
	for _, f := range findings {
		if slices.Contains(out, f.Reason) {
			continue
		}
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(string(f.Reason)) + `\b`).MatchString(explanation) {
			out = append(out, f.Reason)
		}
	}
	return out
}

// riskExplanationRequired is the refusal that carries the findings, so the
// model can redraft or explain.
func riskExplanationRequired(findings []proposal.Finding, missing []proposal.Reason, gaveOne bool) *api.Error {
	var b strings.Builder
	fmt.Fprintf(&b, "this proposal is flagged high risk, with %d finding(s):\n", len(findings))
	for _, f := range findings {
		where := "the whole proposal"
		if f.Request != proposal.NoRequest {
			where = fmt.Sprintf("request %d", f.Request)
		}
		fmt.Fprintf(&b, "- %s (%s): %s\n", f.Reason, where, f.Explanation)
	}
	codes := make([]string, len(missing))
	for i, m := range missing {
		codes[i] = string(m)
	}
	if gaveOne {
		fmt.Fprintf(&b, "Your riskExplanation doesn't name: %s. ", strings.Join(codes, ", "))
	}
	fmt.Fprintf(&b, "High risk doesn't stop a proposal. Resubmit it, or a lower-risk one, with a riskExplanation that names each of %s "+
		"and says, for each, why the change can't be avoided and which lower-risk alternatives you ruled out.", strings.Join(codes, ", "))
	e := api.NewError(api.ReasonRiskExplanationRequired, b.String())
	e.Details = map[string]any{"findings": findings, "unaddressed": codes}
	return e
}

// createError returns the API server's rejection of the create at once
// (base §6.1, §10.2); the server redacts its text before it leaves.
func createError(err error) error {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return err
	}
	msg := status.Status().Message
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err), apierrors.IsRequestEntityTooLargeError(err), apierrors.IsForbidden(err):
		return api.NewError(api.ReasonRejected, "the API server rejected the proposal: "+msg)
	case apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		return api.NewError(api.ReasonTimeout, msg)
	case apierrors.IsTooManyRequests(err):
		e := api.NewError(api.ReasonRateLimited, msg)
		if secs, ok := apierrors.SuggestsClientDelay(err); ok {
			e.Details = map[string]any{"retryAfterSeconds": secs}
		}
		return e
	}
	return err
}

// created is the pinned result: ContentTypeProposalCreated and a
// ProposalCreated, with the spec as submitted.
func (d Deps) created(obj *v1alpha1.SREProposal, findings []proposal.Finding) (catalog.Result, error) {
	spec, err := catalog.JSON(obj.Spec)
	if err != nil {
		return catalog.Result{}, err
	}
	evidence := make([]session.ObjectRef, len(obj.Spec.Evidence))
	for i, e := range obj.Spec.Evidence {
		evidence[i] = session.ObjectRef{APIGroup: e.APIGroup, Kind: e.Kind, Namespace: e.Namespace, Name: e.Name}
	}
	msg := fmt.Sprintf("Proposal %s was created. A person will now review it in kaddie-ui and decide whether to execute it; "+
		"there is no further automated verdict to wait for. Don't propose it again.", obj.Name)
	if len(findings) > 0 {
		msg += " It is flagged high risk, and the person sees each finding next to your riskExplanation."
	}
	content, err := catalog.JSON(api.ProposalCreated{
		Name: obj.Name, UID: string(obj.UID), Spec: json.RawMessage(spec), Evidence: evidence, Message: msg,
	})
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{
		ContentType: api.ContentTypeProposalCreated,
		Content:     content,
		Attribution: namespacesOf(&obj.Spec),
	}, nil
}

// namespacesOf attributes a proposal to the namespaces its requests name
// (kaddie-tools tab §11): the namespace field, a Namespace object's own name,
// and a create body's metadata.namespace. A request naming none is
// cluster-scoped, and every operator may see those (harness §2.4).
func namespacesOf(spec *v1alpha1.SREProposalSpec) api.Attribution {
	var ns []string
	if spec.API != nil {
		for _, r := range spec.API.Requests {
			if r.Namespace != "" {
				ns = append(ns, r.Namespace)
			}
			if r.Resource == "namespaces" && r.APIVersion == "v1" && r.Name != "" {
				ns = append(ns, r.Name)
			}
			if r.Verb == v1alpha1.RequestVerbCreate {
				var body struct {
					Metadata struct {
						Namespace string `json:"namespace"`
					} `json:"metadata"`
				}
				if json.Unmarshal([]byte(r.Body), &body) == nil && body.Metadata.Namespace != "" {
					ns = append(ns, body.Metadata.Namespace)
				}
			}
		}
	}
	return attribution.New(ns, false, nil)
}
