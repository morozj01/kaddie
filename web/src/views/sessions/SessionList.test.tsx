import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { apiError, defaultBackend, renderApp, summary, ts } from '../../test/harness';

const cp = (n: number) => String.fromCodePoint(n);

function list(b = defaultBackend()) {
  b.on('GET', '/api/sessions', (c) => {
    if (c.search.get('pageToken') === 'page2') return { sessions: [summary({ id: 'ses_3', title: 'third' })] };
    return {
      sessions: [
        summary({ id: 'ses_1', title: 'first <b>bold</b>', currentRun: { id: 'r1', state: 'Claimed', attempt: 2, queuedBy: 'Human', queuedAt: ts(1), firstClaimSeq: 4 }, proposals: ['p1', 'p2'], namespaces: ['prod', 'stage'], clusterWide: true }),
        summary({ id: 'ses_2', title: `second${cp(0x202e)}`, source: 'Trigger', trigger: 'crashloop', requestedBy: 'trigger:crashloop', lastRun: { id: 'r0', outcome: 'Failed', reason: 'ResumeLimit', endedAt: ts(50), summary: 'x' } }),
      ],
      nextPageToken: c.search.get('pageToken') ? undefined : 'page2',
    };
  });
  return b;
}

describe('session list', () => {
  it('lists sessions with title, source and trigger, requester, run state, namespaces, proposals and last activity', async () => {
    renderApp({ path: '/sessions', backend: list() });
    const rows = await screen.findAllByRole('row');
    const first = within(rows[1] as HTMLElement);
    expect(first.getByRole('link', { name: 'first <b>bold</b>' }).getAttribute('href')).toBe('/sessions/ses_1');
    expect(rows[1]?.textContent).toContain('Human');
    expect(rows[1]?.textContent).toContain('alice');
    expect(rows[1]?.textContent).toContain('Claimed, attempt 2');
    expect(rows[1]?.textContent).toContain('prod, stage, cluster-wide');
    expect(within(rows[2] as HTMLElement).getAllByRole('cell')[0]?.textContent).toBe('Trigger: crashloop');
    expect(rows[2]?.textContent).toContain('Failed (ResumeLimit)');
    expect(screen.getAllByRole('columnheader').map((h) => h.textContent)).toEqual([
      'Title', 'Source and trigger', 'Requested by', 'Run state', 'Namespaces', 'Proposals', 'Last activity',
    ]);
  });

  it('UT14 a hostile title is text, with its escapes visible', async () => {
    const { container } = renderApp({ path: '/sessions', backend: list() });
    await screen.findAllByRole('row');
    expect(container.querySelector('table b')).toBeNull();
    expect(container.querySelector('table')?.textContent).toContain('second\\u{202E}');
  });

  it('asks for the filters in the URL and keeps only known filter keys', async () => {
    const b = list();
    renderApp({ path: '/sessions?source=Trigger&namespace=prod&requestedBy=alice&bogus=1&token=secret', backend: b });
    await screen.findAllByRole('row');
    const q = b.callsTo('GET', '/api/sessions')[0]?.search;
    expect(Object.fromEntries(q ?? [])).toEqual({ source: 'Trigger', namespace: 'prod', requestedBy: 'alice', pageSize: '50' });
  });

  it('exposes every filter of harness §5.2 as a labelled control and applies them to the URL and the query', async () => {
    const b = list();
    renderApp({ path: '/sessions', backend: b });
    await screen.findAllByRole('row');
    const form = within(screen.getByRole('form', { name: 'Filter sessions' }));
    for (const label of ['Source', 'Trigger', 'Trigger instance', 'Requested by', 'Namespace', 'Object', 'Proposal', 'Started from', 'Started until']) {
      expect(form.getByLabelText(label)).toBeTruthy();
    }
    fireEvent.change(form.getByLabelText('Source'), { target: { value: 'Human' } });
    fireEvent.change(form.getByLabelText('Namespace'), { target: { value: 'prod' } });
    fireEvent.change(form.getByLabelText('Object'), { target: { value: 'apps/Deployment/prod/web' } });
    fireEvent.change(form.getByLabelText('Proposal'), { target: { value: 'fix-web' } });
    fireEvent.change(form.getByLabelText('Started from'), { target: { value: '2026-12-01T09:30' } });
    fireEvent.click(form.getByRole('button', { name: 'Apply filters' }));
    await waitFor(() => expect(b.callsTo('GET', '/api/sessions').length).toBeGreaterThan(1));
    const q = b.callsTo('GET', '/api/sessions').at(-1)?.search;
    expect(q?.get('source')).toBe('Human');
    expect(q?.get('namespace')).toBe('prod');
    expect(q?.get('object')).toBe('apps/Deployment/prod/web');
    expect(q?.get('proposal')).toBe('fix-web');
    expect(q?.get('from')).toBe(new Date('2026-12-01T09:30').toISOString());
  });

  it('refuses an object filter that is not apiGroup/kind/namespace/name', async () => {
    const b = list();
    renderApp({ path: '/sessions', backend: b });
    await screen.findAllByRole('row');
    const before = b.callsTo('GET', '/api/sessions').length;
    fireEvent.change(screen.getByLabelText('Object'), { target: { value: 'Deployment/web' } });
    fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));
    expect((await screen.findByRole('alert')).textContent).toContain('apiGroup/kind/namespace/name');
    expect(b.callsTo('GET', '/api/sessions')).toHaveLength(before);
  });

  it('loads the next page with the token the server gave, keeping the filters', async () => {
    const b = list();
    renderApp({ path: '/sessions?namespace=prod', backend: b });
    fireEvent.click(await screen.findByRole('button', { name: 'Load more sessions' }));
    await screen.findByRole('link', { name: 'third' });
    const last = b.callsTo('GET', '/api/sessions').at(-1)?.search;
    expect(last?.get('pageToken')).toBe('page2');
    expect(last?.get('namespace')).toBe('prod');
    expect(screen.getAllByRole('row')).toHaveLength(4);
    expect(screen.queryByRole('button', { name: 'Load more sessions' })).toBeNull();
  });

  it('says so when nothing matches, and shows the reason when listing fails', async () => {
    const empty = renderApp({ path: '/sessions' });
    expect(await screen.findByText('No sessions match.')).toBeTruthy();
    empty.unmount();
    const b = defaultBackend().on('GET', '/api/sessions', apiError(503, 'StoreUnavailable', 'StoreUnavailable'));
    renderApp({ path: '/sessions', backend: b });
    expect((await screen.findByRole('alert')).textContent).toContain('StoreUnavailable');
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
  });

  it('UT26 a viewer who may not list sessions is told the permission they lack', async () => {
    const b = defaultBackend().on('GET', '/api/sessions', apiError(403, 'Forbidden', 'forbidden: sar_denied'));
    renderApp({ path: '/sessions', backend: b });
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toContain('You lack list on sresessions.kaddie.org at cluster scope');
    expect(alert.textContent).toContain('kubectl auth can-i list sresessions.kaddie.org');
  });

  it('UT26 copy link yields the filters and nothing else', async () => {
    renderApp({ path: '/sessions?namespace=prod&bogus=1', backend: list() });
    await screen.findAllByRole('row');
    fireEvent.click(screen.getByRole('button', { name: 'Copy link' }));
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalledWith(`${window.location.origin}/sessions?namespace=prod`));
  });
});
