import { AppLink } from '../AppLink';
import { ModelBadge, ModelText } from '../ModelBadge';
import { ObjectRef } from '../ObjectRef';
import { Text } from '../Text';
import type { ReactNode } from 'react';

import type { WireRecord } from '../../api/types';
import { routes } from '../../routes';
import { formatInt } from '../../format';
import { Disclosure } from './Disclosure';
import { ProposalCard, type ProposalRisk } from './ProposalCard';
import { arr, num, obj, objectRefs, pretty, splitApiVersion, str, strs } from './decode';
import type { CreatedProposal } from '../../views/sessions/model';

function SystemLine({ children }: { children: ReactNode }) {
  return <p className="system-line">{children}</p>;
}

export function RawJson({ value }: { value: unknown }) {
  return <Text value={pretty(value)} block />;
}

function SessionStartedBody({ data }: { data: unknown }) {
  const d = obj(data);
  return (
    <SystemLine>
      Session started by <Text value={str(d.requestedBy)} /> ({<Text value={str(d.source)} />}
      {str(d.trigger) ? (
        <>
          , trigger <Text value={str(d.trigger)} />
        </>
      ) : null}
      ).
    </SystemLine>
  );
}

function MessageBody({ data }: { data: unknown }) {
  return (
    <div className="bubble bubble-human">
      <Text value={str(obj(data).text)} block />
    </div>
  );
}

function SignalBody({ data }: { data: unknown }) {
  const d = obj(data);
  const objRaw = obj(d.object);
  const { group, version } = splitApiVersion(str(objRaw.apiVersion));
  const name = str(objRaw.name);
  const known = new Set(['trigger', 'triggerInstance', 'fire', 'goal', 'heldFor', 'object', 'payload', 'subject', 'bodyOmitted']);
  const rest = Object.fromEntries(Object.entries(d).filter(([k]) => !known.has(k)));
  return (
    <div className="bubble bubble-signal">
      <dl className="facts">
        {str(d.trigger) ? (
          <>
            <dt>Trigger</dt>
            <dd>
              <AppLink to={routes.trigger(str(d.trigger))}>
                <Text value={str(d.trigger)} />
              </AppLink>
            </dd>
          </>
        ) : null}
        {str(d.triggerInstance) ? (
          <>
            <dt>Trigger instance</dt>
            <dd>
              <AppLink to={routes.trigger(str(d.trigger), 'instances')}>
                <Text value={str(d.triggerInstance)} />
              </AppLink>
            </dd>
          </>
        ) : null}
        {num(d.fire) > 0 ? (
          <>
            <dt>Fire</dt>
            <dd>{num(d.fire)}</dd>
          </>
        ) : null}
        {str(d.heldFor) ? (
          <>
            <dt>Held for</dt>
            <dd>
              <Text value={str(d.heldFor)} />
            </dd>
          </>
        ) : null}
        {name ? (
          <>
            <dt>Object</dt>
            <dd>
              <ObjectRef apiGroup={group} version={version} resource={str(objRaw.resource)} namespace={str(objRaw.namespace)} name={name} />
            </dd>
          </>
        ) : null}
      </dl>
      {str(d.goal) ? (
        <>
          <p className="field-label">Goal</p>
          <Text value={str(d.goal)} block />
        </>
      ) : null}
      {d.bodyOmitted === true ? <p>The webhook payload was over 64 KiB and was dropped; references were kept.</p> : null}
      {d.payload !== undefined ? (
        <>
          <p className="field-label">Payload, as received</p>
          <RawJson value={d.payload} />
        </>
      ) : null}
      {Object.keys(rest).length > 0 ? <RawJson value={rest} /> : null}
    </div>
  );
}

function LlmTurnBody({ data }: { data: unknown }) {
  const d = obj(data);
  const calls = arr(d.toolCalls).map((c) => str(obj(c).name));
  return (
    <div className="bubble bubble-model">
      {str(d.assistantText) ? <ModelText value={str(d.assistantText)} /> : <ModelBadge note="The model wrote no text in this turn." />}
      <p className="meta">
        Model <Text value={str(d.model)} />; input tokens {formatInt(num(d.inputTokens))}, output tokens {formatInt(num(d.outputTokens))}
        {d.wrapUp === true ? '; wrap-up call' : ''}
      </p>
      {calls.length > 0 ? (
        <p className="meta">
          Requested tool calls: <Text value={calls.join(', ')} />
        </p>
      ) : null}
    </div>
  );
}

function ToolRow({ call, result }: { call?: WireRecord; result?: WireRecord }) {
  const c = obj(call?.data);
  const r = obj(result?.data);
  const tool = str(c.tool) || str(r.tool);
  const refs = objectRefs(c.objects);
  const namespaces = strs(c.namespaces);
  return (
    <div className="toolrow">
      <p className="toolrow-head">
        <strong>Tool call</strong> <Text value={tool} />
        {str(c.source) ? (
          <>
            {' '}
            from <Text value={str(c.source)} />
          </>
        ) : null}
        {' · '}
        {result ? (
          <>
            <Text value={str(r.outcome)} /> · {formatInt(num(r.bytes))} bytes
          </>
        ) : (
          'no result recorded'
        )}
      </p>
      {refs.length > 0 ? (
        <p className="toolrow-refs">
          Read:{' '}
          {refs.map((o, i) => (
            <span key={i}>
              {i > 0 ? ', ' : ''}
              <ObjectRef {...o} />
            </span>
          ))}
        </p>
      ) : null}
      {namespaces.length > 0 || c.clusterWide === true ? (
        <p className="toolrow-refs">
          Namespaces: {namespaces.length > 0 ? <Text value={namespaces.join(', ')} /> : 'none'}
          {c.clusterWide === true ? '; cluster-wide' : ''}
        </p>
      ) : null}
      <Disclosure label="arguments and result">
        {call ? (
          <>
            <p className="field-label">Arguments</p>
            <ModelText value={pretty(c.arguments)} note="The model chose these arguments." />
          </>
        ) : null}
        {result ? (
          <>
            <p className="field-label">
              Result (untrusted data{r.truncated === true ? `; truncated, ${formatInt(num(r.omittedBytes))} bytes omitted` : ''})
            </p>
            <Text value={str(r.content) || str(r.error)} block />
          </>
        ) : null}
      </Disclosure>
    </div>
  );
}

function ToolCallBody({ call, result }: { call: WireRecord; result?: WireRecord }) {
  return <ToolRow call={call} {...(result ? { result } : {})} />;
}

function ToolResultBody({ result }: { result: WireRecord }) {
  return <ToolRow result={result} />;
}

function ProposalCreatedBody({ record, risk }: { record: WireRecord; risk?: ProposalRisk }) {
  const d = obj(record.data);
  const created: CreatedProposal = {
    seq: record.seq,
    name: str(d.name),
    uid: str(d.uid),
    spec: obj(d.spec),
    evidence: arr(d.evidence),
  };
  return <ProposalCard created={created} {...(risk ? { risk } : {})} compact />;
}

function ProposalUpdateBody({ data }: { data: unknown }) {
  const d = obj(data);
  return (
    <div>
      <SystemLine>
        The agent re-read proposal <Text value={str(d.name)} />. What it saw is as observed at the time, not the proposal&apos;s current
        state.
      </SystemLine>
      <Disclosure label="what the agent recorded">
        <ModelText value={pretty(d.observed)} />
      </Disclosure>
    </div>
  );
}

function BudgetHitBody({ data }: { data: unknown }) {
  const d = obj(data);
  return (
    <SystemLine>
      Budget reached: <Text value={str(d.budget)} /> (limit {formatInt(num(d.limit))}).
    </SystemLine>
  );
}

function RunResumedBody({ data }: { data: unknown }) {
  const d = obj(data);
  const list = (label: string, v: unknown) =>
    strs(v).length > 0 ? (
      <li>
        {label}: <Text value={strs(v).join(', ')} />
      </li>
    ) : null;
  return (
    <div>
      <SystemLine>
        Run resumed as attempt {num(d.attempt)} after <Text value={str(d.reason)} />, from record {num(d.resumedFromSeq)}.
      </SystemLine>
      <ul className="facts-list">
        {list('Reconciled proposals', d.reconciledProposals)}
        {list('Re-executed tool calls', d.reexecutedToolCalls)}
        {list('Interrupted tool calls', d.interruptedToolCalls)}
      </ul>
    </div>
  );
}

function CompactionBody({ data }: { data: unknown }) {
  const d = obj(data);
  const covers = arr(d.coversSeq);
  const kind = str(d.kind);
  return (
    <div>
      <SystemLine>
        {kind === 'Cleared' ? (
          <>Cleared {arr(d.clearedToolResults).length} tool results</>
        ) : kind === 'Summarized' ? (
          <>
            Summarised records {num(covers[0])}–{num(covers[1])}
          </>
        ) : (
          <>
            Compaction (<Text value={kind} />)
          </>
        )}
        ; tokens {formatInt(num(d.tokensBefore))} to {formatInt(num(d.tokensAfter))}.
      </SystemLine>
      {str(d.summary) ? (
        <Disclosure label="the summary">
          <ModelText value={str(d.summary)} />
        </Disclosure>
      ) : null}
    </div>
  );
}

function ContextAssembledBody({ data }: { data: unknown }) {
  const d = obj(data);
  return (
    <SystemLine>
      Context assembled: records {num(d.tailFromSeq)}–{num(d.tailToSeq)} verbatim, case file version {num(d.caseFileVersion)}, about{' '}
      {formatInt(num(d.tokenEstimate))} tokens.
    </SystemLine>
  );
}

function CaseFileBody({ data }: { data: unknown }) {
  return <SystemLine>Case file updated to version {num(obj(data).version)}. The latest version is in the side panel.</SystemLine>;
}

function NoteBody({ data }: { data: unknown }) {
  const d = obj(data);
  const text = ['kind', 'text', 'message', 'reason', 'detail'].map((k) => str(d[k])).filter(Boolean);
  return text.length > 0 ? (
    <SystemLine>
      <Text value={text.join(': ')} />
    </SystemLine>
  ) : (
    <RawJson value={data} />
  );
}

function RunQueuedBody({ data }: { data: unknown }) {
  const d = obj(data);
  return (
    <SystemLine>
      Run queued (attempt {num(d.attempt)}) by <Text value={str(d.queuedBy)} />, reason <Text value={str(d.reason)} />.
    </SystemLine>
  );
}

function RunClaimedBody({ data }: { data: unknown }) {
  const d = obj(data);
  return (
    <SystemLine>
      Run claimed by the agent (attempt {num(d.attempt)}, lease {num(d.leaseSeconds)} s).
    </SystemLine>
  );
}

function RunEndedBody({ data }: { data: unknown }) {
  const d = obj(data);
  return (
    <div>
      <SystemLine>
        Run ended: <Text value={str(d.outcome)} />, reason <Text value={str(d.reason)} /> (attempt {num(d.attempt)}).
      </SystemLine>
      {str(d.summary) ? <ModelText value={str(d.summary)} note="The model's summary of the run." /> : null}
    </div>
  );
}

function OpaqueBody({ record }: { record: WireRecord }) {
  return (
    <div>
      <p>
        <strong>
          opaque record of type <Text value={record.type} />
        </strong>
      </p>
      <RawJson value={record.data} />
    </div>
  );
}

export interface RecordBodyProps {
  record: WireRecord;
  result?: WireRecord;
  riskOf?: (name: string) => ProposalRisk | undefined;
}

export function RecordBody({ record, result, riskOf }: RecordBodyProps) {
  const data = record.data;
  switch (record.type) {
    case 'session_started':
      return <SessionStartedBody data={data} />;
    case 'message':
      return <MessageBody data={data} />;
    case 'signal':
      return <SignalBody data={data} />;
    case 'run_queued':
      return <RunQueuedBody data={data} />;
    case 'run_claimed':
      return <RunClaimedBody data={data} />;
    case 'run_ended':
      return <RunEndedBody data={data} />;
    case 'llm_turn':
      return <LlmTurnBody data={data} />;
    case 'tool_call':
      return <ToolCallBody call={record} {...(result ? { result } : {})} />;
    case 'tool_result':
      return <ToolResultBody result={record} />;
    case 'proposal_created': {
      const risk = riskOf?.(str(obj(data).name));
      return <ProposalCreatedBody record={record} {...(risk ? { risk } : {})} />;
    }
    case 'proposal_update':
      return <ProposalUpdateBody data={data} />;
    case 'budget_hit':
      return <BudgetHitBody data={data} />;
    case 'run_resumed':
      return <RunResumedBody data={data} />;
    case 'compaction':
      return <CompactionBody data={data} />;
    case 'context_assembled':
      return <ContextAssembledBody data={data} />;
    case 'case_file':
      return <CaseFileBody data={data} />;
    case 'note':
      return <NoteBody data={data} />;
    default:
      return <OpaqueBody record={record} />;
  }
}

