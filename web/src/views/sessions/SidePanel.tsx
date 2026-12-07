import { useEffect, useRef, useState } from 'react';

import type { SessionSummary, WireRecord } from '../../api/types';
import { AppLink } from '../../components/AppLink';
import { ModelGenerated, ModelText } from '../../components/ModelBadge';
import { ObjectRef } from '../../components/ObjectRef';
import { arr, objectRefs, obj, str, strs } from '../../components/records/decode';
import { ProposalCard } from '../../components/records/ProposalCard';
import { Text } from '../../components/Text';
import { CopyLink } from '../../components/CopyLink';
import { formatInt } from '../../format';
import { routes } from '../../routes';
import { createdProposals, latestCaseFile, modelSaw, type ModelSaw } from './model';

function CaseFilePanel({ records }: { records: readonly WireRecord[] }) {
  const cf = latestCaseFile(records);
  if (!cf) return <p className="muted">The agent has not written a case file yet.</p>;
  const d = cf.document;
  const findings = arr(d.findings);
  const hypotheses = arr(d.hypotheses);
  const proposals = arr(d.proposals);
  return (
    <ModelGenerated className="case-file" note="The agent's own notes. May be wrong.">
      <p className="muted">Version {cf.version}, as of record #{cf.seq}.</p>
      {findings.length > 0 ? (
        <>
          <h3>Findings</h3>
          <ul>
            {findings.map((f, i) => {
              const evidence = objectRefs(obj(f).evidence);
              return (
                <li key={i}>
                  <Text value={str(obj(f).text)} />
                  {evidence.length > 0 ? (
                    <span className="evidence">
                      {' '}
                      Evidence:{' '}
                      {evidence.map((o, j) => (
                        <span key={j}>
                          {j > 0 ? ', ' : ''}
                          <ObjectRef {...o} />
                        </span>
                      ))}
                    </span>
                  ) : null}
                </li>
              );
            })}
          </ul>
        </>
      ) : null}
      {hypotheses.length > 0 ? (
        <>
          <h3>Hypotheses</h3>
          <ul>
            {hypotheses.map((h, i) => (
              <li key={i}>
                <Text value={str(obj(h).status) || 'Unknown'} className="status-word" />: <Text value={str(obj(h).text)} />
              </li>
            ))}
          </ul>
        </>
      ) : null}
      {proposals.length > 0 ? (
        <>
          <h3>Proposals, with intent</h3>
          <ul>
            {proposals.map((p, i) => (
              <li key={i}>
                {str(obj(p).name) ? (
                  <AppLink to={routes.proposal(str(obj(p).name))}>
                    <Text value={str(obj(p).name)} />
                  </AppLink>
                ) : null}
                : <Text value={str(obj(p).intent)} />
              </li>
            ))}
          </ul>
        </>
      ) : null}
      {strs(d.openQuestions).length > 0 ? (
        <>
          <h3>Open questions</h3>
          <ul>
            {strs(d.openQuestions).map((q, i) => (
              <li key={i}>
                <Text value={q} />
              </li>
            ))}
          </ul>
        </>
      ) : null}
      {strs(d.nextSteps).length > 0 ? (
        <>
          <h3>Next steps</h3>
          <ul>
            {strs(d.nextSteps).map((q, i) => (
              <li key={i}>
                <Text value={q} />
              </li>
            ))}
          </ul>
        </>
      ) : null}
    </ModelGenerated>
  );
}

function RunSaw({ saw, sessionId, open, highlighted }: { saw: ModelSaw; sessionId: string; open: boolean; highlighted: boolean }) {
  const [shown, setShown] = useState(open);
  const root = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (open) {
      setShown(true);
      root.current?.scrollIntoView?.({ block: 'nearest' });
    }
  }, [open]);
  return (
    <div ref={root} className={highlighted ? 'saw saw-highlight' : 'saw'} data-run={saw.runId} aria-current={highlighted ? 'location' : undefined}>
      <button type="button" aria-expanded={shown} onClick={() => setShown(!shown)}>
        {shown ? 'Hide' : 'Show'} what the model saw in run <Text value={saw.runId || '(no run)'} />
      </button>{' '}
      <CopyLink to={routes.session(sessionId, { run: saw.runId })} ariaLabel={`Copy link to run ${saw.runId}`} />
      {shown ? (
        <div>
          {saw.contexts.map((c) => (
            <ul key={c.seq} className="saw-list">
              <li>
                Prompt version <Text value={c.promptVersion} />, hash <Text value={c.promptHash} />
              </li>
              <li>
                Header hash <Text value={c.headerHash} />
              </li>
              <li>
                Case file version {c.caseFileVersion}; records {c.tailFromSeq}–{c.tailToSeq} verbatim
              </li>
              <li>About {formatInt(c.tokenEstimate)} tokens</li>
            </ul>
          ))}
          {saw.compactions.map((c) => (
            <div key={c.seq}>
              <p>
                {c.kind === 'Cleared' ? (
                  <>Cleared {c.cleared} tool results</>
                ) : c.kind === 'Summarized' ? (
                  <>
                    Summarised records {c.covers?.[0] ?? '?'}–{c.covers?.[1] ?? '?'}
                  </>
                ) : (
                  <>
                    Compaction <Text value={c.kind} />
                  </>
                )}{' '}
                (record #{c.seq}; tokens {formatInt(c.tokensBefore)} to {formatInt(c.tokensAfter)})
              </p>
              {c.summary ? <ModelText value={c.summary} /> : null}
            </div>
          ))}
          {saw.contexts.length === 0 && saw.compactions.length === 0 ? <p className="muted">Nothing recorded.</p> : null}
        </div>
      ) : null}
    </div>
  );
}

export interface SidePanelProps {
  summary: SessionSummary;
  records: readonly WireRecord[];
  runParam: string | null;
}

export function SidePanel({ summary, records, runParam }: SidePanelProps) {
  const saw = modelSaw(records);
  const created = createdProposals(records);
  const known = new Set(created.map((c) => c.name));
  const missing = summary.proposals.filter((n) => !known.has(n));
  return (
    <aside className="side-panel" aria-label="Session details">
      <section aria-labelledby="sp-case">
        <h2 id="sp-case">Case file</h2>
        <CaseFilePanel records={records} />
      </section>
      <section aria-labelledby="sp-saw">
        <h2 id="sp-saw">What the model saw</h2>
        {saw.length === 0 ? <p className="muted">No context records yet.</p> : null}
        {saw.map((s) => (
          <RunSaw key={s.runId} saw={s} sessionId={summary.id} open={runParam === s.runId} highlighted={runParam === s.runId} />
        ))}
        {runParam && !saw.some((s) => s.runId === runParam) ? (
          <p role="status">
            Run <Text value={runParam} /> has no recorded context in this session.
          </p>
        ) : null}
      </section>
      <section aria-labelledby="sp-prop">
        <h2 id="sp-prop">Proposals</h2>
        {created.length === 0 && missing.length === 0 ? <p className="muted">This session created no proposals.</p> : null}
        {created.map((c) => (
          <ProposalCard key={c.seq} created={c} compact />
        ))}
        {missing.length > 0 ? (
          <p className="muted">
            Also named by the summary, with no proposal_created record loaded: <Text value={missing.join(', ')} />
          </p>
        ) : null}
      </section>
      <section aria-labelledby="sp-obj">
        <h2 id="sp-obj">Objects</h2>
        {summary.objects.length === 0 ? <p className="muted">No objects recorded.</p> : null}
        <ul className="refs">
          {summary.objects.map((o, i) => (
            <li key={i}>
              <ObjectRef {...o} />
            </li>
          ))}
        </ul>
        {summary.objectsTruncated ? (
          <p role="note">
            The list is truncated: the session touched more objects than the {summary.objects.length} references the summary keeps.
          </p>
        ) : null}
      </section>
    </aside>
  );
}
