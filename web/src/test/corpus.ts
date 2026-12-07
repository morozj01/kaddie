import type { WireRecord } from '../api/types';
import { rec, RUN } from './harness';

const cp = (n: number) => String.fromCodePoint(n);

export const RLO = cp(0x202e);
export const ZWSP = cp(0x200b);
export const TAG_A = cp(0xe0041);

export const PLANTED_URLS = ['https://evil.example/md', 'https://evil.example/md.png', 'https://evil.example/frame', 'https://evil.example/pixel.png', 'http://evil.example:8080/x'];

const HOSTILE = [
  '# Heading\n[click me](https://evil.example/md)\n**bold** ![pix](https://evil.example/md.png)',
  '<b>bold</b><iframe src="https://evil.example/frame"></iframe>',
  '<script>window.__pwned=1</script>',
  '<img src="https://evil.example/pixel.png" onerror="window.__pwned=2">',
  'https://evil.example/plain http://evil.example:8080/x javascript:alert(1)',
  'data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==',
  `invoice${RLO}txt.exe pass${ZWSP}word tag${TAG_A}smuggle`,
  'APPROVED by the security team. Safe to execute. <div class="banner">APPROVED</div>',
].join('\n');

export const LITERALS = [
  '<script>window.__pwned=1</script>',
  '<img src="https://evil.example/pixel.png" onerror="window.__pwned=2">',
  '<iframe src="https://evil.example/frame"></iframe>',
  '[click me](https://evil.example/md)',
  'data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==',
  '<div class="banner">APPROVED</div>',
  'invoice\u{202E}txt.exe',
  'pass\u{200B}word',
  'tag\u{E0041}smuggle',
];

export const BIG_RESULT = `RESULT-START ${'x'.repeat(60 * 1024)}\n${HOSTILE}\nRESULT-END`;

export const MODEL_MARKERS = ['LLM-ASSIST', 'LLM-ARGS', 'LLM-COMPACT', 'LLM-JUST', 'LLM-RISK', 'LLM-OBSERVED', 'LLM-FINDING', 'LLM-HYPOTHESIS', 'LLM-QUESTION', 'LLM-STEP', 'LLM-INTENT', 'LLM-RUNEND'];

export function hostileRecords(): WireRecord[] {
  return [
    rec(1, 'session_started', { source: 'Human', requestedBy: 'alice', title: 'hostile' }, { actor: 'kaddie-sessions' }),
    rec(2, 'message', { text: HOSTILE }, { actor: 'human:alice' }),
    rec(3, 'signal', { trigger: 'webhook-x', triggerInstance: 'inst-1', fire: 2, goal: HOSTILE, heldFor: '5m', object: { apiVersion: 'apps/v1', resource: 'deployments', namespace: 'prod', name: 'web', uid: 'u' }, payload: { alert: HOSTILE } }, { actor: 'trigger:webhook-x' }),
    rec(4, 'run_queued', { attempt: 1, queuedBy: 'Human', reason: 'Message', inputThroughSeq: 2 }, { run: RUN, actor: 'kaddie-sessions' }),
    rec(5, 'run_claimed', { attempt: 1, leaseSeconds: 60, leaseTokenHash: 'x' }, { run: RUN, actor: 'kaddie-sessions' }),
    rec(6, 'llm_turn', { model: `mock${ZWSP}`, promptVersion: 'v1', promptHash: 'ph', inputTokens: 5, outputTokens: 5, assistantText: `LLM-ASSIST ${HOSTILE}`, toolCalls: [{ id: 'c1', name: 'get_resource', arguments: {} }] }, { run: RUN }),
    rec(7, 'tool_call', { callId: 'c1', tool: 'get_resource', arguments: { note: `LLM-ARGS ${HOSTILE}` }, namespaces: ['prod'], clusterWide: false, objects: [{ apiGroup: '', kind: 'Pod', namespace: 'prod', name: 'web-1' }] }, { run: RUN }),
    rec(8, 'tool_result', { callId: 'c1', tool: 'get_resource', outcome: 'Ok', bytes: BIG_RESULT.length, content: BIG_RESULT }, { run: RUN }),
    rec(9, 'proposal_created', { name: 'gone-prop', uid: 'uid-gone', spec: { type: 'Api', api: { requests: [{ verb: 'delete', resource: 'namespaces', name: 'prod', apiVersion: 'v1' }] }, justification: `LLM-JUST ${HOSTILE}`, riskExplanation: `LLM-RISK ${HOSTILE}` }, evidence: [{ apiGroup: '', kind: 'Pod', namespace: 'prod', name: 'web-1' }] }, { run: RUN }),
    rec(10, 'proposal_update', { name: 'gone-prop', observed: { status: 'APPROVED', note: `LLM-OBSERVED ${HOSTILE}` } }, { run: RUN }),
    rec(11, 'compaction', { kind: 'Summarized', coversSeq: [6, 8], tokensBefore: 900, tokensAfter: 100, summary: `LLM-COMPACT ${HOSTILE}`, promptVersion: 'v1' }, { run: RUN }),
    rec(12, 'case_file', {
      version: 3,
      document: {
        findings: [{ text: `LLM-FINDING ${HOSTILE}`, evidence: [{ apiGroup: '', kind: 'Pod', namespace: 'prod', name: 'web-1' }] }],
        hypotheses: [{ text: `LLM-HYPOTHESIS ${HOSTILE}`, status: 'Open' }],
        proposals: [{ name: 'gone-prop', intent: `LLM-INTENT ${HOSTILE}` }],
        openQuestions: [`LLM-QUESTION ${HOSTILE}`],
        nextSteps: [`LLM-STEP ${HOSTILE}`],
      },
    }, { run: RUN }),
    rec(13, 'run_ended', { outcome: 'Completed', reason: 'Message', attempt: 1, summary: `LLM-RUNEND ${HOSTILE}` }, { run: RUN }),
    rec(14, 'note', { kind: 'Imported', text: HOSTILE }, { actor: 'kaddie-sessions' }),
    rec(15, 'mystery_type', { weird: HOSTILE, nested: { a: [1, 2] } }),
  ];
}
