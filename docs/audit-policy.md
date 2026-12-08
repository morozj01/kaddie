# Audit policy

Kaddie keeps no audit trail of its own for cluster writes (P1). The Kubernetes
audit log is the record: it holds who changed what, as whom, and for proposal
executions the proposal that caused it. The detections in `deploy/detections`
read it. `deploy/audit/policy.yaml` is the suggested policy; the chart does not
install it, because an audit policy is a file the kube-apiserver reads at startup
(`--audit-policy-file`), which only whoever runs the control plane can set.

## The policy

Rules are evaluated in order and the first match wins. A request that matches no
rule is not recorded.

| Rule | Level | Records | Why |
| --- | --- | --- | --- |
| 1 | `RequestResponse` | `sreproposals`, `sreproposals/status`, `sreconfigs`, `sretriggers`, `sretriggers/status` (group `kaddie.org`), every verb | Proposal outcomes, kill-switch changes and settings changes, in full. `sretriggers` is the addition of harness §11.2. D1, D11 and D12 read these. |
| 2 | `RequestResponse` | Writes to anything in `rbac.authorization.k8s.io` and `admissionregistration.k8s.io`, and to CustomResourceDefinitions | Changes to what governs the security model, the agent's read role included. D3 and D5 read these, and UD5 reads the subjects of a binding from the request body. |
| 3 | `Metadata` | Every request by the `kaddie-tools` and `kaddie-agent` ServiceAccounts | Reads kaddie-tools makes for the agent. A request as `kaddie-agent` should never appear (D1). The identities assume the chart's default namespace, `kaddie-system`. |

Add the policy's rules ahead of the rules you already have. Two things then stay
with your own policy:

- **Writes to workload resources.** Base §9.3 asks your policy to record them at
  `Request` level or higher, so a proposal-driven change can be joined to its
  proposal by the acting user and the `User-Agent` suffix
  `kaddie-proposal/<uid>`. D2, D4 and UD4 read these events, at `Metadata` level
  at least. `test/infra/audit-policy-tail.yaml` is the simplest version: every
  write at `Metadata`, then `level: None`. The kind cluster the e2e tests use
  runs the deploy policy followed by exactly that file.
- **Token requests.** UD5's second rule (a token requested for kaddie-ui's
  ServiceAccount by anything but a kubelet) needs `create` on
  `serviceaccounts/token` recorded, which the baseline write rule above covers.

The cluster audit log also records `SubjectAccessReview` and `TokenReview`
creates by kaddie-sessions and kaddie-tools, at `Metadata`, under your baseline
write rule (harness §11.2). You may add a rule for them.

## What each detection needs

`deploy/detections/sigma` holds the rules that read the audit log, and
`deploy/detections/prometheus` the ones that read metrics. `go test
./test/detections/...` runs every Sigma rule against events captured from kind
under the deploy policy and the baseline, and checks which rules see what.

| Detection | Reads | Needs |
| --- | --- | --- |
| D1 | `kaddie.org` events, any request as `kaddie-agent` | Rules 1 and 3 |
| D2 | Writes with the `kaddie-proposal/` suffix from a client other than kaddie-ui | Baseline write rule. The spec's full D2 compares an executed proposal's requests with the writes under its uid, a join of two events. Sigma cannot express it; do it in your SIEM from the `sreproposals/status` event (rule 1) and the writes |
| D3, D5 | RBAC, CRD events | Rule 2 |
| D4, UD4 | Writes with the `kaddie-proposal/` suffix or the `kaddie-ui/` User-Agent | Baseline write rule |
| D11, D12 | `sreconfigs` events; D11 reads `requestObject` | Rule 1 at `RequestResponse` |
| UD5 | Binding subjects in the request body; token requests | Rule 2 at `RequestResponse`; baseline write rule |
| HD1 | kaddie-sessions' JSON audit log lines (`audit: true`) | Shipping the pod logs to your SIEM |

D6 (the second half, the proposal quota) is not a rule in this repository. The
quota is a ResourceQuota on `sreproposals` in `kaddie-system`; alert on
`kube_resourcequota` from kube-state-metrics if you run it.

## Managed control planes

EKS, GKE and AKS take no `--audit-policy-file`. Each records its own audit log
at levels the provider chooses. Check the three things below on your cluster
before relying on a rule, with a real write to a `SREConfig` and a real
proposal outcome.

| Need | EKS | GKE | AKS |
| --- | --- | --- | --- |
| Turn the audit log on | Enable the `audit` control plane log type (cluster logging). Events go to the CloudWatch log group `/aws/eks/<cluster>/cluster`, streams named `kube-apiserver-audit-*` | Admin Activity audit logs for the Kubernetes Engine API are always on. Enable Data Access audit logs (`DATA_READ`, `DATA_WRITE`) for `container.googleapis.com` to record reads and the writes Admin Activity leaves out | Add a diagnostic setting on the cluster for the `kube-audit` category (all verbs). `kube-audit-admin` leaves out get and list, so it hides rule 3's reads |
| Rule 1 and 2 bodies (`requestObject`) | Present at the level AWS sets for the resource. Check that a `sreconfigs` patch carries `requestObject.spec.mode`; D11 and D12 need it | GKE records the request in `protoPayload.request` for admin writes. Map `requestObject.*` to that field when you convert the Sigma rules | The `kube-audit` log has the Kubernetes audit event as is, including the levels AKS sets |
| Rule 3 (every request by two ServiceAccounts) | Filter the log by `user.username`; no policy change is possible | Data Access logs, filtered by `protoPayload.authenticationInfo.principalEmail`'s Kubernetes identity | `kube-audit` category, filtered by `user.username` |
| Where a rule's `userAgent` comes from | `userAgent` | `protoPayload.requestMetadata.callerSuppliedUserAgent` | `userAgent` |

Sigma is converted to each SIEM's query language with the SIEM's own backend
(for example `sigma-cli` with the Splunk, Elasticsearch, Loki or Azure Sentinel
pipelines). Map `objectRef.*`, `user.username`, `verb`, `userAgent`,
`requestURI` and `requestObject.*` in the pipeline that matches your log's field
names. GKE and EKS wrap the Kubernetes event in their own envelope; the field
list above is the one thing to adapt.

## kaddie-sessions logs

kaddie-sessions writes audit events as JSON log lines with `audit: true`:
`session.started`, `session.message`, `session.deleted`, `run.queued`,
`run.claimed`, `run.ended`, `export.started`, `import.completed`,
`access.denied`, `auth.rejected`, `leader.acquired` and `leader.lost` (Session
Store §16.3). They carry identifiers, usernames, reason codes and sizes and
never content. Ship them to the same SIEM as the cluster audit log. Session
actions are not in the kube-apiserver audit log, because kaddie-sessions is not
the API server.
