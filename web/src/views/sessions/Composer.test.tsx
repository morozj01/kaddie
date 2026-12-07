import { act, fireEvent, screen, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { MAX_MESSAGE_BYTES, type SessionSummary } from '../../api/types';
import {
  apiError,
  basicRecords,
  defaultBackend,
  json,
  kubeForbidden,
  kubeNotFound,
  renderApp,
  RUN,
  serveSession,
  SESSION_ID,
  SRECONFIG_PATH,
  sreConfig,
  sseStream,
  summary,
  ts,
  type FakeBackend,
} from '../../test/harness';
import { TEMPLATES } from './Composer';

const POST = `/api/sessions/${SESSION_ID}/messages`;
const KIB16 = MAX_MESSAGE_BYTES;

function sessionApp(b: FakeBackend = defaultBackend(), sum: Partial<SessionSummary> = {}) {
  serveSession(b, { summary: summary(sum), records: basicRecords() });
  b.on('GET', /^\/api\/sessions\/[^/]+\/follow$/, (c) => sseStream(c.signal).response);
  return renderApp({ path: `/sessions/${SESSION_ID}`, backend: b, reconnectDelay: () => 0 });
}

async function sessionComposer() {
  const box = (await screen.findByLabelText('Message to the agent')) as HTMLTextAreaElement;
  await waitFor(() => expect(box.disabled).toBe(false));
  return box;
}

const type = (box: HTMLElement, value: string) => fireEvent.change(box, { target: { value } });
const sendButton = () => screen.getByRole('button', { name: 'Send message' }) as HTMLButtonElement;
const posts = (b: FakeBackend) => b.callsTo('POST', POST);
const idOf = (c: { body: unknown } | undefined) => (c?.body as { clientRequestId: string }).clientRequestId;

describe('composer counter and size limit', () => {
  it('UT18 the counter counts UTF-8 bytes, not characters', async () => {
    sessionApp();
    const box = await sessionComposer();
    type(box, 'a€\u{1F600}');
    expect(screen.getByText('8 / 16,384 bytes')).toBeTruthy();
  });

  it('UT18 a message over 16 KiB is refused in the client: the button is off, a form submit and Ctrl+Enter send nothing, and nothing goes on the wire', async () => {
    const { backend } = sessionApp();
    const box = await sessionComposer();
    type(box, 'x'.repeat(17 * 1024));
    expect(sendButton().disabled).toBe(true);
    expect(box.getAttribute('aria-invalid')).toBe('true');
    expect(screen.getByRole('alert').textContent).toContain('is 17,408 bytes. The limit is 16 KiB');
    fireEvent.submit(box.closest('form') as HTMLFormElement);
    fireEvent.keyDown(box, { key: 'Enter', ctrlKey: true });
    fireEvent.keyDown(box, { key: 'Enter', metaKey: true });
    await act(async () => {
      await Promise.resolve();
    });
    expect(posts(backend)).toHaveLength(0);
  });

  it('UT18 the limit is exact: 16384 bytes goes, 16385 does not, and a multi-byte character straddling the limit counts whole', async () => {
    const { backend } = sessionApp();
    backend.on('POST', POST, json({ seq: 9, runQueued: true, followUpPending: false }));
    const box = await sessionComposer();
    type(box, 'x'.repeat(KIB16 + 1));
    expect(sendButton().disabled).toBe(true);
    type(box, 'x'.repeat(KIB16 - 1) + '€');
    expect(sendButton().disabled).toBe(true);
    type(box, 'x'.repeat(KIB16));
    expect(sendButton().disabled).toBe(false);
    fireEvent.click(sendButton());
    await waitFor(() => expect(posts(backend)).toHaveLength(1));
    expect((posts(backend)[0]?.body as { text: string }).text).toHaveLength(KIB16);
  });

  it('an empty or blank message cannot be sent', async () => {
    const { backend } = sessionApp();
    const box = await sessionComposer();
    expect(sendButton().disabled).toBe(true);
    type(box, '  \n ');
    expect(sendButton().disabled).toBe(true);
    fireEvent.keyDown(box, { key: 'Enter', ctrlKey: true });
    expect(posts(backend)).toHaveLength(0);
  });
});

describe('composer sending', () => {
  it('sends the text exactly as typed, with a clientRequestId, and clears the box after it is recorded', async () => {
    const { backend } = sessionApp();
    backend.on('POST', POST, json({ seq: 9, runQueued: true, followUpPending: false }));
    const box = await sessionComposer();
    const typed = '  why\n\n<b>is it</b> down?  ';
    type(box, typed);
    fireEvent.click(sendButton());
    expect(await screen.findByText(/Message recorded as record #9/)).toBeTruthy();
    const call = posts(backend)[0];
    expect((call?.body as { text: string }).text).toBe(typed);
    expect(idOf(call)).toMatch(/\S{8,}/);
    expect(Object.keys(call?.body as object).sort()).toEqual(['clientRequestId', 'text']);
    expect(call?.headers['authorization']).toBe('Bearer kube-token-123');
    expect(box.value).toBe('');
  });

  it('Ctrl+Enter sends through the same guarded path', async () => {
    const { backend } = sessionApp();
    backend.on('POST', POST, json({ seq: 9, runQueued: true, followUpPending: false }));
    const box = await sessionComposer();
    type(box, 'go');
    fireEvent.keyDown(box, { key: 'Enter', ctrlKey: true });
    await waitFor(() => expect(posts(backend)).toHaveLength(1));
  });

  it('UT18 a retried post of the same text reuses one clientRequestId; a new message gets a new one; an edited text gets a new one', async () => {
    const { backend } = sessionApp();
    let attempt = 0;
    backend.on('POST', POST, () => {
      attempt++;
      if (attempt <= 2) return apiError(503, 'Unavailable', 'try again');
      return json({ seq: 9, runQueued: true, followUpPending: false });
    });
    const box = await sessionComposer();
    type(box, 'first');
    fireEvent.click(sendButton());
    await screen.findByText('Server message:', { exact: false });
    expect(box.value).toBe('first');
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => expect(posts(backend)).toHaveLength(2));
    await screen.findByRole('button', { name: 'Retry' });
    fireEvent.click(sendButton());
    await screen.findByText(/Message recorded as record #9/);
    const ids = posts(backend).map(idOf);
    expect(ids).toHaveLength(3);
    expect(new Set(ids).size).toBe(1);

    type(box, 'second');
    fireEvent.click(sendButton());
    await waitFor(() => expect(posts(backend)).toHaveLength(4));
    expect(idOf(posts(backend)[3])).not.toBe(ids[0]);

    await waitFor(() => expect(box.value).toBe(''));
    type(box, 'second');
    fireEvent.click(sendButton());
    await waitFor(() => expect(posts(backend)).toHaveLength(5));
    expect(idOf(posts(backend)[4])).not.toBe(idOf(posts(backend)[3]));
  });

  it('UT18 an edit between attempts is a different message and gets its own clientRequestId', async () => {
    const { backend } = sessionApp();
    backend.on('POST', POST, apiError(503, 'Unavailable', 'try again'));
    const box = await sessionComposer();
    type(box, 'draft one');
    fireEvent.click(sendButton());
    await waitFor(() => expect(posts(backend)).toHaveLength(1));
    await screen.findByRole('button', { name: 'Retry' });
    type(box, 'draft two');
    fireEvent.click(sendButton());
    await waitFor(() => expect(posts(backend)).toHaveLength(2));
    expect(idOf(posts(backend)[1])).not.toBe(idOf(posts(backend)[0]));
  });

  it('UT18 kaddie-sessions\' reasons are shown as the server gave them, and the text stays', async () => {
    const { backend } = sessionApp();
    const box = await sessionComposer();
    for (const [status, code, message] of [
      [413, 'TooLarge', 'message is 20000 bytes; the limit is 16384'],
      [429, 'QuotaExceeded', 'session record quota reached'],
      [409, 'Halted', 'the system is halted'],
    ] as const) {
      backend.on('POST', POST, apiError(status, code, message));
      type(box, `try ${code}`);
      fireEvent.click(sendButton());
      const note = await screen.findByText(message);
      expect(note.closest('div')?.textContent).toContain(code);
      expect(box.value).toBe(`try ${code}`);
    }
  });

  it('sending turns the button off so a double click cannot post twice', async () => {
    const { backend } = sessionApp();
    let release!: () => void;
    backend.on('POST', POST, () => new Promise((r) => (release = () => r(json({ seq: 9, runQueued: true, followUpPending: false })))));
    const box = await sessionComposer();
    type(box, 'once');
    fireEvent.click(sendButton());
    await waitFor(() => expect((screen.getByRole('button', { name: 'Sending…' }) as HTMLButtonElement).disabled).toBe(true));
    fireEvent.click(screen.getByRole('button', { name: 'Sending…' }));
    fireEvent.keyDown(box, { key: 'Enter', ctrlKey: true });
    await act(async () => release());
    await screen.findByText(/Message recorded/);
    expect(posts(backend)).toHaveLength(1);
  });
});

describe('composer during a run', () => {
  it('explains queueing while a run is in progress, and says when a follow-up run was queued', async () => {
    const { backend } = sessionApp(defaultBackend(), {
      currentRun: { id: RUN, state: 'Running', attempt: 1, queuedBy: 'Human', queuedAt: ts(3), firstClaimSeq: 4 },
    });
    backend.on('POST', POST, json({ seq: 9, runQueued: false, followUpPending: true }));
    const box = await sessionComposer();
    expect(screen.getByText(/A run is in progress\. Your message is added to the session now, and one follow-up run is queued/)).toBeTruthy();
    type(box, 'also check the node');
    fireEvent.click(sendButton());
    expect(await screen.findByText(/A follow-up run is queued and starts when the current run ends/)).toBeTruthy();
  });

  it('shows no queueing note when nothing is running', async () => {
    sessionApp();
    await sessionComposer();
    expect(screen.queryByText(/A run is in progress\. Your message/)).toBeNull();
  });
});

describe('composer templates', () => {
  it('UT18 templates only insert text into the box and never send', async () => {
    const { backend } = sessionApp();
    const box = await sessionComposer();
    type(box, 'note: ');
    for (const t of TEMPLATES) {
      fireEvent.click(screen.getByRole('button', { name: t.label }));
      await waitFor(() => expect(box.value).toContain(t.text));
    }
    expect(box.value.startsWith('note: ')).toBe(true);
    expect(posts(backend)).toHaveLength(0);
    expect(backend.calls.filter((c) => c.method === 'POST')).toHaveLength(0);
  });
});

describe('composer and the system mode', () => {
  it('UT18 is off with the reason while the system is Halted, and history stays readable', async () => {
    const b = defaultBackend().on('GET', SRECONFIG_PATH, sreConfig('Halted', { reason: 'maintenance window', changedBy: 'bob' }));
    const { backend } = sessionApp(b);
    const box = (await screen.findByLabelText('Message to the agent')) as HTMLTextAreaElement;
    await waitFor(() => expect(screen.getByText(/maintenance window/, { selector: '.composer-halted *, .composer-halted' })).toBeTruthy());
    expect(box.disabled).toBe(true);
    expect(sendButton().disabled).toBe(true);
    for (const t of TEMPLATES) expect((screen.getByRole('button', { name: t.label }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.submit(box.closest('form') as HTMLFormElement);
    expect(posts(backend)).toHaveLength(0);
    expect(screen.getByRole('feed', { name: 'Session transcript' })).toBeTruthy();
  });

  it('UT18 a missing SREConfig is treated as Halted and says so', async () => {
    const b = defaultBackend().on('GET', SRECONFIG_PATH, kubeNotFound('sreconfigs.kaddie.org "default"'));
    sessionApp(b);
    await waitFor(() => expect(screen.getByText(/SREConfig\/default is missing, so the system is treated as Halted/)).toBeTruthy());
    expect((await screen.findByLabelText('Message to the agent') as HTMLTextAreaElement).disabled).toBe(true);
  });

  it('UT18 an SREConfig the viewer cannot read is treated as Halted, and the reason names the permission', async () => {
    const b = defaultBackend().on('GET', SRECONFIG_PATH, kubeForbidden('get', 'sreconfigs', 'kaddie.org'));
    sessionApp(b);
    await waitFor(() => expect(screen.getAllByText(/can.t be read with your permissions, so it is treated as Halted/).length).toBeGreaterThan(0));
    expect((await screen.findByLabelText('Message to the agent') as HTMLTextAreaElement).disabled).toBe(true);
    expect(document.body.textContent).toContain('get sreconfigs.kaddie.org');
  });

  it('ExecutionPaused does not stop composing: the agent can still talk', async () => {
    const b = defaultBackend().on('GET', SRECONFIG_PATH, sreConfig('ExecutionPaused', { reason: 'freeze' }));
    sessionApp(b);
    const box = await sessionComposer();
    type(box, 'hello');
    expect(sendButton().disabled).toBe(false);
  });
});

describe('start a session from the list', () => {
  it('posts the first message with a clientRequestId and opens the new session', async () => {
    const b = defaultBackend();
    serveSession(b, { summary: summary({ id: 'ses_new' }), records: basicRecords().map((r) => ({ ...r })) });
    b.on('GET', /^\/api\/sessions\/[^/]+\/follow$/, (c) => sseStream(c.signal).response);
    b.on('POST', '/api/sessions', json({ sessionId: 'ses_new', runId: 'run_1', seq: 2 }));
    const { backend } = renderApp({ path: '/sessions', backend: b, reconnectDelay: () => 0 });
    const box = (await screen.findByLabelText('Ask the agent')) as HTMLTextAreaElement;
    await waitFor(() => expect(box.disabled).toBe(false));
    type(box, 'Why is payments crashlooping?');
    fireEvent.click(screen.getByRole('button', { name: 'Start session' }));
    await waitFor(() => expect(backend.callsTo('POST', '/api/sessions')).toHaveLength(1));
    const call = backend.callsTo('POST', '/api/sessions')[0];
    expect((call?.body as { message: string }).message).toBe('Why is payments crashlooping?');
    expect(idOf(call)).toMatch(/\S{8,}/);
    await waitFor(() => expect(screen.getByRole('feed', { name: 'Session transcript' })).toBeTruthy());
    expect(backend.callsTo('GET', '/api/sessions/ses_new').length).toBeGreaterThan(0);
  });

  it('UT18 a start that fails is retried with the same clientRequestId', async () => {
    const b = defaultBackend();
    let n = 0;
    b.on('POST', '/api/sessions', () => (++n === 1 ? apiError(503, 'Unavailable', 'try again') : apiError(409, 'Halted', 'halted')));
    const { backend } = renderApp({ path: '/sessions', backend: b });
    const box = (await screen.findByLabelText('Ask the agent')) as HTMLTextAreaElement;
    await waitFor(() => expect(box.disabled).toBe(false));
    type(box, 'Why?');
    fireEvent.click(screen.getByRole('button', { name: 'Start session' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Retry' }));
    await waitFor(() => expect(backend.callsTo('POST', '/api/sessions')).toHaveLength(2));
    const [a, c] = backend.callsTo('POST', '/api/sessions');
    expect(idOf(a)).toBe(idOf(c));
  });
});
