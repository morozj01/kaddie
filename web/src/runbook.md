# Break-glass runbook

Use these steps, in order, when the agent or the system must stop. Each step depends on less of the system than the one before it. Steps L1 and L5 are the soft switches the System page offers. Steps L2 to L4 and L6 need kubectl and nothing from Kaddie.

## How to read the levels

The kill switch never limits what a person can do with their own permissions. It stops Kaddie's components from acting.

Returning to Enabled resumes nothing by itself. Aborted runs stay aborted. Triggers fire again on their next match.

## L1. Halt the system (soft stop, fully reversible)

Effect: the agent aborts in-flight runs and makes no LLM calls. kaddie-tools refuses every call and creates no proposal. Executors refuse every proposal. kaddie-sessions starts no session or run and fires no trigger, and keeps history readable. A missing SREConfig behaves the same way.

Depends on: components behaving correctly.

```
kubectl patch sreconfig default --type merge -p '{"spec":{"mode":"Halted","reason":"...","changedBy":"<you>"}}'
```

To pause execution only, set mode to ExecutionPaused. The agent may still reason and propose, but executors refuse every proposal.

## L2. Stop all proposing

Effect: kaddie-tools can no longer create proposals for the agent. The API server enforces this through RBAC. Investigation and external tools keep working.

Depends on: nothing in the Kaddie system.

```
kubectl -n kaddie-system delete rolebinding kaddie-agent-propose
```

## L3. Stop all cluster reads by the agent

Effect: kaddie-tools can no longer read the cluster for the agent, and triggers can no longer watch it.

Depends on: nothing in the Kaddie system.

```
kubectl delete clusterrolebinding kaddie-agent-read
```

## L4. Stop the agent

Effect: all agent activity stops, including LLM traffic.

Depends on: nothing.

```
kubectl -n kaddie-system scale deployment kaddie-agent --replicas=0
```

## L5. Pause triggers

Effect: no automatic session starts. People can still start sessions.

Depends on: kaddie-sessions behaving correctly.

```
kubectl patch sreconfig default --type merge -p '{"spec":{"triggersPaused":true}}'
```

## L6. Stop all sessions

Effect: no sessions at all, human or automatic. Proposals and the kill switch are unaffected. Proposal retention pauses until kaddie-sessions returns.

Depends on: nothing.

```
kubectl -n kaddie-system scale deployment kaddie-sessions --replicas=0
```

## Beyond the soft switches

Revoke kaddie-git-writer's git credential on the git host, suspend reconciliation of the cluster's deployment repository, or revert a merged commit.
