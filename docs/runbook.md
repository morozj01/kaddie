# Break-glass runbook

Six steps stop Kaddie, from the gentlest to the most complete. Each is a single
command, takes effect without a deploy, and is undone with a single command.
Levels follow base §8.2; L5 and the scaling of kaddie-sessions are the
additions of harness §10.

None of them limits what a human can do with their own permissions: the kill
switch is not a security boundary for people (base §8.1).

Run every command as a human who may do it. Use the namespace the chart is
installed in (`kaddie-system` below). `helm upgrade` assumes release `kaddie`,
chart `charts/kaddie` (or the published chart) and the values you installed
with; `--reuse-values` keeps them.

If a GitOps controller (Argo CD, Flux) manages the release, it puts back what
you delete or scale, usually within minutes. Suspend its sync for the
Application or HelmRelease before L2, L3, L4 or L6, and resume it when you undo
the step. L1 and L5 change an `SREConfig`, which Helm does not own, so
controllers leave them alone.

| Level | Stops | Needs | Undo |
| --- | --- | --- | --- |
| [L1](#l1-halt-the-system) | Everything that acts, softly | Components behaving | Patch `mode: Enabled` |
| [L2](#l2-stop-proposing) | New proposals | Nothing in Kaddie | `helm upgrade` |
| [L3](#l3-stop-reading-the-cluster) | The agent's reads of the cluster | Nothing in Kaddie | `helm upgrade` |
| [L4](#l4-stop-the-agent) | All agent activity and LLM traffic | Nothing | Scale back up |
| [L5](#l5-pause-automatic-sessions) | Automatic sessions | kaddie-sessions | Patch `triggersPaused: false` |
| [L6](#l6-stop-all-sessions) | All sessions, and retention | Nothing | Scale back up |

## L1: Halt the system

```
kubectl patch sreconfig default --type merge \
  -p '{"spec":{"mode":"Halted","reason":"<why>","changedBy":"<you>"}}'
```

**Effect.** Every component acts within 5 seconds. kaddie-sessions accepts no
start, resume, message or claim and aborts queued runs (reason `Halted`);
history stays readable and export works. kaddie-tools refuses every tool call
and creates no proposal. kaddie-agent aborts in-flight runs and makes no LLM
calls. kaddie-ui shows the mode and refuses to execute proposals. A missing
`SREConfig/default` has the same effect as `Halted`.

**Depends on.** The components behaving as specified. If you cannot trust them,
use L2 and L3, which the API server enforces, or L4.

**Check.** `kubectl get sreconfig default -o jsonpath='{.spec.mode}'` prints
`Halted`; `kaddie_control_mode{mode="Halted"}` is `1` in every component's
metrics; D11 and D12 record the change from the audit log.

**Undo.**

```
kubectl patch sreconfig default --type merge \
  -p '{"spec":{"mode":"Enabled","reason":"<why>","changedBy":"<you>"}}'
```

Returning to `Enabled` resumes nothing by itself: aborted runs stay aborted, and
people start new sessions.

`mode: ExecutionPaused` is the lighter step: the agent still reasons and
proposes, and kaddie-ui refuses to execute.

## L2: Stop proposing

```
kubectl -n kaddie-system delete rolebinding kaddie-agent-propose
```

**Effect.** kaddie-tools can no longer create `SREProposal` objects for the
agent. The API server enforces it through RBAC, on the next request. The agent
keeps investigating, kaddie-tools keeps serving reads, and people keep using
kaddie-ui. A `propose` call comes back as a refusal.

**Depends on.** Nothing in Kaddie.

**Check.** `kubectl auth can-i create sreproposals --as=system:serviceaccount:kaddie-system:kaddie-tools -n kaddie-system` prints `no`. D5 and D3 report the delete.

**Undo.** Render the binding again:

```
helm upgrade kaddie charts/kaddie --namespace <release namespace> --reuse-values
```

Helm recreates objects of its release that are missing, so no other change is
needed. A GitOps sync does the same.

## L3: Stop reading the cluster

```
kubectl delete clusterrolebinding kaddie-agent-read
```

**Effect.** kaddie-tools cannot read the cluster for the agent: every read
comes back as `Forbidden`, on the next request. Triggers cannot watch the
cluster either (a v1.1 feature): kaddie-sessions shares this binding for its
trigger evaluator. Proposing is unaffected, since a proposal needs no read.

**Depends on.** Nothing in Kaddie.

**Check.** `kubectl auth can-i list pods --as=system:serviceaccount:kaddie-system:kaddie-tools` prints `no`. `kaddie_tools_reads_forbidden_total` rises as the agent tries.

**Undo.** `helm upgrade` as for L2. The role `kaddie-agent-read` itself is
untouched: only its binding was deleted.

## L4: Stop the agent

```
kubectl -n kaddie-system scale deployment kaddie-agent --replicas=0
```

**Effect.** No kaddie-agent pod runs, so there is no agent activity and no LLM
traffic. Runs queue in kaddie-sessions and wait; nothing claims them. Proposals
that exist stay as they are, and people can still review and execute them.

**Depends on.** Nothing.

**Check.** `kubectl -n kaddie-system get pods -l app.kubernetes.io/name=kaddie-agent` is empty.

**Undo.**

```
kubectl -n kaddie-system scale deployment kaddie-agent --replicas=2
```

Use your `agent.replicas` value (default 2). A run that stayed queued is
claimed when the agent returns, unless you halted meanwhile.

## L5: Pause automatic sessions

```
kubectl patch sreconfig default --type merge -p '{"spec":{"triggersPaused":true}}'
```

**Effect.** The trigger evaluator evaluates nothing, fires nothing and writes no
trigger instances, in any mode. Humans still start and use sessions.

**Depends on.** kaddie-sessions behaving correctly, since it runs the
evaluator. Use L6 if it does not.

**Note.** v1 ships no triggers (they arrive in v1.1), so L5 has nothing to stop
yet. The field is a kill-switch field, changeable by anyone who may change
`mode`, and declarative `SREConfig` manifests must omit it (base §4.3).

**Undo.**

```
kubectl patch sreconfig default --type merge -p '{"spec":{"triggersPaused":false}}'
```

Instances already firing stay firing; conditions that turned true meanwhile fire
at their next evaluation.

## L6: Stop all sessions

```
kubectl -n kaddie-system scale deployment kaddie-sessions --replicas=0
```

**Effect.** No session is started, continued or read, by a human or
automatically, and the agent cannot claim runs. kaddie-ui shows no session.
Proposals and the kill switch are unaffected: kaddie-tools still answers, and
people still execute proposals in kaddie-ui's proposal pages. Proposal
retention pauses until kaddie-sessions returns, and the proposal quota bounds
what accumulates meanwhile (harness §6.5, base §6.1).

**Depends on.** Nothing.

**Check.** `kubectl -n kaddie-system get pods -l app.kubernetes.io/name=kaddie-sessions` is empty.

**Undo.**

```
kubectl -n kaddie-system scale deployment kaddie-sessions --replicas=1
```

Use `sessions.replicas` (1 with the filesystem driver). Wait for the pod to be
ready and elected leader; callers get `503` until then. Sessions kept by the
store are unchanged, and runs that were in flight resume when their attempt
allows, or end with their reason.

## After a break-glass

1. Find what happened: kaddie-ui's session pages for the transcript, and the
   cluster audit log for who changed what (docs/audit-policy.md).
2. Undo the steps in the reverse order. L2 and L3 mutate objects the chart owns,
   so the `helm upgrade` is the one place that reconciles them with your
   values.
3. Leave `reason` and `changedBy` on `SREConfig` describing the incident: they
   are the record.

## How this is tested

`test/e2e/breakglass_test.go` runs L1, L2, L3, L4 and L6 with the commands above
on a kind cluster (`make e2e FOCUS=T31`): L2 and L3 must refuse the very next
request, the `helm upgrade` must bring each back, and the cluster is left as
found. L5 waits for triggers.
