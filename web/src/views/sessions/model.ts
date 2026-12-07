import type { CurrentRun, WireRecord } from '../../api/types';
import { arr, num, obj, str, strs, type Obj } from '../../components/records/decode';

export interface RunInfo {
  id: string;
  attempt: number;
  queuedBy: string;
  reason: string;
  state: string;
  ended?: { at: string; outcome: string; reason: string; summary: string };
  turns: number;
  toolCalls: number;
  inputTokens: number;
  proposals: number;
  resumes: { seq: number; attempt: number; reason: string }[];
  budgetHits: { budget: string; limit: number }[];
}

export type Row =
  | { kind: 'run'; key: string; run: RunInfo }
  | {
      kind: 'record';
      key: string;
      record: WireRecord;
      seqs: number[];
      result?: WireRecord;
    };

export interface Transcript {
  rows: Row[];
  runs: Map<string, RunInfo>;
  rowOfSeq: Map<number, number>;
}

function newRun(id: string): RunInfo {
  return {
    id,
    attempt: 1,
    queuedBy: '',
    reason: '',
    state: 'Queued',
    turns: 0,
    toolCalls: 0,
    inputTokens: 0,
    proposals: 0,
    resumes: [],
    budgetHits: [],
  };
}

function foldIntoRun(run: RunInfo, r: WireRecord): void {
  const d = obj(r.data);
  const attempt = num(d.attempt);
  if (attempt > run.attempt) run.attempt = attempt;
  switch (r.type) {
    case 'run_queued':
      run.queuedBy = str(d.queuedBy);
      run.reason = str(d.reason);
      break;
    case 'run_claimed':
      if (!run.ended) run.state = 'Claimed';
      break;
    case 'run_ended':
      run.ended = { at: r.ts, outcome: str(d.outcome), reason: str(d.reason), summary: str(d.summary) };
      run.state = str(d.outcome) || 'Ended';
      break;
    case 'llm_turn':
      run.turns += 1;
      run.inputTokens += num(d.inputTokens);
      break;
    case 'compaction':
      run.inputTokens += num(d.inputTokens);
      break;
    case 'tool_call':
      run.toolCalls += 1;
      break;
    case 'proposal_created':
      run.proposals += 1;
      break;
    case 'run_resumed':
      run.resumes.push({ seq: r.seq, attempt: num(d.attempt), reason: str(d.reason) });
      break;
    case 'budget_hit':
      run.budgetHits.push({ budget: str(d.budget), limit: num(d.limit) });
      break;
  }
}

export function buildTranscript(records: readonly WireRecord[], current?: CurrentRun): Transcript {
  const rows: Row[] = [];
  const runs = new Map<string, RunInfo>();
  const rowOfSeq = new Map<number, number>();
  const callRowByCallId = new Map<string, number>();
  let currentRunId = '';

  for (const r of records) {
    if (r.run && r.run !== currentRunId) {
      currentRunId = r.run;
      let run = runs.get(r.run);
      if (!run) {
        run = newRun(r.run);
        runs.set(r.run, run);
      }
      rows.push({ kind: 'run', key: `run-${r.run}-${rows.length}`, run });
    }
    if (r.run) {
      let run = runs.get(r.run);
      if (!run) {
        run = newRun(r.run);
        runs.set(r.run, run);
      }
      foldIntoRun(run, r);
    }

    if (r.type === 'tool_result') {
      const callId = str(obj(r.data).callId);
      const at = callId ? callRowByCallId.get(callId) : undefined;
      const row = at === undefined ? undefined : rows[at];
      if (at !== undefined && row?.kind === 'record' && !row.result) {
        row.result = r;
        row.seqs.push(r.seq);
        rowOfSeq.set(r.seq, at);
        continue;
      }
    }
    const index = rows.length;
    rows.push({ kind: 'record', key: `rec-${r.seq}`, record: r, seqs: [r.seq] });
    rowOfSeq.set(r.seq, index);
    if (r.type === 'tool_call') {
      const callId = str(obj(r.data).callId);
      if (callId) callRowByCallId.set(callId, index);
    }
  }

  if (current) {
    const run = runs.get(current.id);
    if (run && !run.ended) run.state = current.state;
  }
  return { rows, runs, rowOfSeq };
}

export interface CaseFile {
  seq: number;
  version: number;
  document: Obj;
}

export function latestCaseFile(records: readonly WireRecord[]): CaseFile | null {
  for (let i = records.length - 1; i >= 0; i--) {
    const r = records[i];
    if (r?.type === 'case_file') {
      const d = obj(r.data);
      return { seq: r.seq, version: num(d.version), document: obj(d.document) };
    }
  }
  return null;
}

export interface ModelSaw {
  runId: string;
  contexts: { seq: number; promptVersion: string; promptHash: string; headerHash: string; caseFileVersion: number; tailFromSeq: number; tailToSeq: number; tokenEstimate: number }[];
  compactions: {
    seq: number;
    kind: string;
    cleared: number;
    covers: [number, number] | null;
    tokensBefore: number;
    tokensAfter: number;
    summary: string;
  }[];
}

export function modelSaw(records: readonly WireRecord[]): ModelSaw[] {
  const byRun = new Map<string, ModelSaw>();
  const entry = (id: string): ModelSaw => {
    let m = byRun.get(id);
    if (!m) {
      m = { runId: id, contexts: [], compactions: [] };
      byRun.set(id, m);
    }
    return m;
  };
  for (const r of records) {
    if (r.type !== 'context_assembled' && r.type !== 'compaction') continue;
    const d = obj(r.data);
    const m = entry(r.run);
    if (r.type === 'context_assembled') {
      m.contexts.push({
        seq: r.seq,
        promptVersion: str(d.promptVersion),
        promptHash: str(d.promptHash),
        headerHash: str(d.headerHash),
        caseFileVersion: num(d.caseFileVersion),
        tailFromSeq: num(d.tailFromSeq),
        tailToSeq: num(d.tailToSeq),
        tokenEstimate: num(d.tokenEstimate),
      });
    } else {
      const covers = arr(d.coversSeq);
      m.compactions.push({
        seq: r.seq,
        kind: str(d.kind),
        cleared: arr(d.clearedToolResults).length,
        covers: covers.length === 2 ? [num(covers[0]), num(covers[1])] : null,
        tokensBefore: num(d.tokensBefore),
        tokensAfter: num(d.tokensAfter),
        summary: str(d.summary),
      });
    }
  }
  return [...byRun.values()];
}

export interface CreatedProposal {
  seq: number;
  name: string;
  uid: string;
  spec: Obj;
  evidence: unknown[];
}

export function createdProposals(records: readonly WireRecord[]): CreatedProposal[] {
  const out: CreatedProposal[] = [];
  for (const r of records) {
    if (r.type !== 'proposal_created') continue;
    const d = obj(r.data);
    const name = str(d.name);
    if (name) out.push({ seq: r.seq, name, uid: str(d.uid), spec: obj(d.spec), evidence: arr(d.evidence) });
  }
  return out;
}

export function latestInput(records: readonly WireRecord[], lastInputSeq: number): WireRecord | undefined {
  for (let i = records.length - 1; i >= 0; i--) {
    const r = records[i];
    if (r && r.seq === lastInputSeq) return r;
  }
  return undefined;
}

export { strs };
