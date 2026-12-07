import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import axe from 'axe-core';
import { describe, expect, it } from 'vitest';

import type { SessionSummary } from '../../api/types';
import { apiError, defaultBackend, kubeForbidden, kubeNotFound, renderApp, SRECONFIG_PATH, SSAR_PATH, summary, type FakeBackend } from '../../test/harness';
import { configBody, proposal, riskyView, view } from '../proposals/fixtures';

const PROPOSALS = '/api/proposals';
const TRIGGERS = '/api/k8s/apis/kaddie.org/v1alpha1/sretriggers';
const DEPLOYMENTS = '/api/k8s/apis/apps/v1/namespaces/kaddie-system/deployments';
const QUOTAS = '/api/k8s/api/v1/namespaces/kaddie-system/resourcequotas';

const REPOS = [{ name: 'infra', url: 'https://git.example/infra.git', targetBranch: 'main', protectedPaths: ['secrets/**'], deployPaths: [{ name: 'prod', path: 'clusters/prod', tool: 'Kustomize' }] }];

function config(mode: string, spec: object = {}) {
  return {
    apiVersion: 'kaddie.org/v1alpha1',
    kind: 'SREConfig',
    metadata: { name: 'default', resourceVersion: '7' },
    spec: { mode, reason: mode === 'Enabled' ? 'ok' : 'incident', changedBy: 'bob', triggersPaused: false, api: { enabled: true }, repositories: REPOS, ...spec },
  };
}

function systemBackend(cfg: object = config('Enabled')): FakeBackend {
  return defaultBackend()
    .on('GET', SRECONFIG_PATH, cfg)
    .on('GET', PROPOSALS, { items: [] })
    .on('GET', TRIGGERS, { items: [] })
    .on('GET', DEPLOYMENTS, { items: [] })
    .on('GET', QUOTAS, { items: [] })
    .on('PATCH', SRECONFIG_PATH, (c) => ({ ...config('Enabled'), spec: { ...config('Enabled').spec, ...((c.body as { spec: object }).spec ?? {}) } }));
}

const open = (b: FakeBackend, path = '/system') => renderApp({ path, backend: b });
const btn = (name: string | RegExp) => screen.getByRole('button', { name }) as HTMLButtonElement;
const patchesOf = (b: FakeBackend) => b.callsTo('PATCH', SRECONFIG_PATH);

async function enabledButton(name: string) {
  await waitFor(() => expect(btn(name).disabled).toBe(false));
  return btn(name);
}

describe('kill switch (T6.8, UT19)', () => {
  it('UT19 Halt needs a reason and patches mode, reason and changedBy set to the viewer', async () => {
    const b = systemBackend();
    open(b);
    fireEvent.click(await enabledButton('Halt'));
    const dialog = await screen.findByRole('dialog');
    expect(dialog.textContent).toContain('in-flight runs will be aborted');
    const confirm = within(dialog).getByRole('button', { name: 'Halt' }) as HTMLButtonElement;
    await waitFor(() => expect(dialog.textContent).toContain('changedBy: alice'));
    expect(confirm.disabled).toBe(true);
    fireEvent.change(within(dialog).getByLabelText('Reason (required)'), { target: { value: '  runaway agent  ' } });
    expect(confirm.disabled).toBe(false);
    fireEvent.click(confirm);
    await waitFor(() => expect(patchesOf(b)).toHaveLength(1));
    const call = patchesOf(b)[0]!;
    expect(call.headers['content-type']).toBe('application/merge-patch+json');
    expect(call.search.get('dryRun')).toBeNull();
    expect(call.body).toEqual({ spec: { mode: 'Halted', reason: 'runway agent'.replace('runway', 'runaway'), changedBy: 'alice' } });
    await screen.findByText('Mode set to Halted as alice.');
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it('Pause execution patches the same three fields with its own mode', async () => {
    const b = systemBackend();
    open(b);
    fireEvent.click(await enabledButton('Pause execution'));
    const dialog = await screen.findByRole('dialog');
    expect(dialog.textContent).toContain('Executors refuse to act on any proposal');
    await waitFor(() => expect(dialog.textContent).toContain('changedBy: alice'));
    fireEvent.change(within(dialog).getByLabelText('Reason (required)'), { target: { value: 'window' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Pause execution' }));
    await waitFor(() => expect(patchesOf(b)).toHaveLength(1));
    expect(patchesOf(b)[0]!.body).toEqual({ spec: { mode: 'ExecutionPaused', reason: 'window', changedBy: 'alice' } });
  });

  it('T6.8 UT19 Resume re-reads SREConfig before it opens, then patches Enabled with a reason', async () => {
    const b = systemBackend(config('Halted'));
    open(b);
    await screen.findAllByText('incident');
    const reads = b.callsTo('GET', SRECONFIG_PATH).length;
    fireEvent.click(await enabledButton('Resume'));
    await screen.findByRole('dialog');
    expect(b.callsTo('GET', SRECONFIG_PATH).length).toBeGreaterThan(reads);
    const dialog = screen.getByRole('dialog');
    await waitFor(() => expect(dialog.textContent).toContain('changedBy: alice'));
    fireEvent.change(within(dialog).getByLabelText('Reason (required)'), { target: { value: 'fixed' } });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Resume' }));
    await waitFor(() => expect(patchesOf(b)).toHaveLength(1));
    expect(patchesOf(b)[0]!.body).toEqual({ spec: { mode: 'Enabled', reason: 'fixed', changedBy: 'alice' } });
  });

  it('T6.8 Resume stays off when the fresh read of SREConfig fails, and nothing is patched', async () => {
    let n = 0;
    const b = systemBackend();
    b.on('GET', SRECONFIG_PATH, () => (++n <= 2 ? config('Halted') : kubeForbidden('get', 'sreconfigs', 'kaddie.org')));
    open(b);
    await screen.findAllByText('incident');
    fireEvent.click(await enabledButton('Resume'));
    await screen.findByText(/Resume stays off: SREConfig could not be read again/);
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(patchesOf(b)).toHaveLength(0);
  });

  it('UT19 a viewer who can’t read SREConfig has Resume disabled, treated as Halted, the permission named; Halt still works', async () => {
    const b = systemBackend();
    b.on('GET', SRECONFIG_PATH, kubeForbidden('get', 'sreconfigs', 'kaddie.org'));
    open(b);
    await screen.findByText(/treated as Halted/, { selector: 'strong' });
    expect(screen.getAllByText('You lack get on sreconfigs.kaddie.org at cluster scope').length).toBeGreaterThan(0);
    await waitFor(() => expect(btn('Halt').disabled).toBe(false));
    expect(btn('Resume').disabled).toBe(true);
    expect(screen.getAllByText(/Resume stays off: SREConfig can’t be read/).length).toBeGreaterThan(0);
  });

  it('a viewer without patch on sreconfigs sees every control disabled with the permission named, never hidden', async () => {
    const b = systemBackend();
    b.on('POST', SSAR_PATH, { status: { allowed: false } });
    open(b);
    await waitFor(() => expect(screen.getAllByText(/Requires patch on sreconfigs\.kaddie\.org/).length).toBeGreaterThanOrEqual(4));
    for (const name of ['Pause execution', 'Halt', 'Pause triggers', 'Check changes (dry run)', 'Apply settings']) expect(btn(name).disabled).toBe(true);
  });

  it('Pause triggers patches triggersPaused alone and says humans keep working', async () => {
    const b = systemBackend();
    open(b);
    fireEvent.click(await enabledButton('Pause triggers'));
    const dialog = await screen.findByRole('dialog');
    expect(dialog.textContent).toContain('Human sessions continue');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Pause triggers' }));
    await waitFor(() => expect(patchesOf(b)).toHaveLength(1));
    expect(patchesOf(b)[0]!.body).toEqual({ spec: { triggersPaused: true } });
  });

  it('Resume triggers is offered when triggers are paused and patches false', async () => {
    const b = systemBackend(config('Enabled', { triggersPaused: true }));
    open(b);
    fireEvent.click(await enabledButton('Resume triggers'));
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Resume triggers' }));
    await waitFor(() => expect(patchesOf(b)).toHaveLength(1));
    expect(patchesOf(b)[0]!.body).toEqual({ spec: { triggersPaused: false } });
  });

  it('a refused patch shows the server’s reason inside the dialog and keeps it open', async () => {
    const b = systemBackend();
    b.on('PATCH', SRECONFIG_PATH, apiError(422, 'Invalid', 'reason too long'));
    open(b);
    fireEvent.click(await enabledButton('Pause triggers'));
    const dialog = await screen.findByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Pause triggers' }));
    await waitFor(() => expect(dialog.textContent).toContain('reason too long'));
    expect(screen.getByRole('dialog')).toBeTruthy();
  });
});

describe('mode and settings (T6.8)', () => {
  it('shows mode, reason, changedBy, triggersPaused, api.enabled, repositories with protected and deploy paths, and the expiry', async () => {
    const b = systemBackend(config('ExecutionPaused', { triggersPaused: true }));
    b.on('GET', '/api/config', configBody(3600));
    open(b);
    const section = await screen.findByRole('region', { name: 'Mode and settings' });
    await waitFor(() => expect(section.textContent).toContain('ExecutionPaused'));
    for (const t of ['incident', 'bob', 'Yes', 'api.enabled is true', 'infra', 'https://git.example/infra.git', 'secrets/**', 'prod=clusters/prod', '3600 seconds']) {
      await waitFor(() => expect(section.textContent).toContain(t));
    }
  });

  it('T19 a missing SREConfig says so and keeps the kill switch from pretending', async () => {
    const b = systemBackend();
    b.on('GET', SRECONFIG_PATH, kubeNotFound('sreconfig'));
    open(b);
    await screen.findByText(/SREConfig\/default does not exist, so the system is treated as Halted/);
    expect(screen.getByRole('region', { name: 'Settings editor' }).textContent).toContain('can’t be edited');
    await waitFor(() => expect(screen.getAllByText(/The installer creates it/).length).toBeGreaterThan(0));
    expect(btn('Halt').disabled).toBe(true);
  });

  it('T6.8 the settings editor sends a merge patch with no mode, reason or changedBy, after a dry run and a diff', async () => {
    const b = systemBackend();
    b.on('PATCH', SRECONFIG_PATH, (c) => {
      const spec = (c.body as { spec: { api?: object } }).spec;
      return { ...config('Enabled'), spec: { ...config('Enabled').spec, ...spec } };
    });
    open(b);
    const editor = (await screen.findByLabelText('Settings (YAML)')) as HTMLTextAreaElement;
    await waitFor(() => expect(editor.value).toContain('enabled: true'));
    expect(editor.value).not.toMatch(/mode|changedBy|triggersPaused/);
    fireEvent.change(editor, { target: { value: editor.value.replace('enabled: true', 'enabled: false') } });
    await waitFor(() => expect(btn('Check changes (dry run)').disabled).toBe(false));
    expect(btn('Apply settings').disabled).toBe(true);
    fireEvent.click(btn('Check changes (dry run)'));
    await screen.findByText('The server’s dry run would change these fields:');
    expect(patchesOf(b)).toHaveLength(1);
    expect(patchesOf(b)[0]!.search.get('dryRun')).toBe('All');
    expect(patchesOf(b)[0]!.headers['content-type']).toBe('application/merge-patch+json');
    const row = screen.getByRole('rowheader', { name: 'api.enabled' }).closest('tr') as HTMLElement;
    expect(row.textContent).toContain('true');
    expect(row.textContent).toContain('false');
    await waitFor(() => expect(btn('Apply settings').disabled).toBe(false));
    fireEvent.click(btn('Apply settings'));
    await screen.findByText('Settings applied.');
    expect(patchesOf(b)).toHaveLength(2);
    expect(patchesOf(b)[1]!.search.get('dryRun')).toBeNull();
    for (const p of patchesOf(b)) {
      expect(p.body).toEqual({ spec: { api: { enabled: false } } });
      expect(JSON.stringify(p.body)).not.toMatch(/mode|reason|changedBy|triggersPaused/);
    }
  });

  it('T6.8 kill-switch fields typed into the editor are refused before anything is sent', async () => {
    const b = systemBackend();
    open(b);
    const editor = (await screen.findByLabelText('Settings (YAML)')) as HTMLTextAreaElement;
    await waitFor(() => expect(editor.value).toContain('enabled'));
    fireEvent.change(editor, { target: { value: `mode: Enabled\n${editor.value}` } });
    await waitFor(() => expect(btn('Check changes (dry run)').disabled).toBe(false));
    fireEvent.click(btn('Check changes (dry run)'));
    const alert = await screen.findByText(/mode is a kill-switch field/);
    expect(alert.closest('[role="alert"]')).toBeTruthy();
    expect(patchesOf(b)).toHaveLength(0);
  });

  it('Apply is off again once the text is edited after a dry run', async () => {
    const b = systemBackend();
    open(b);
    const editor = (await screen.findByLabelText('Settings (YAML)')) as HTMLTextAreaElement;
    await waitFor(() => expect(editor.value).toContain('enabled: true'));
    fireEvent.change(editor, { target: { value: editor.value.replace('enabled: true', 'enabled: false') } });
    await waitFor(() => expect(btn('Check changes (dry run)').disabled).toBe(false));
    fireEvent.click(btn('Check changes (dry run)'));
    await screen.findByText('The server’s dry run would change these fields:');
    await waitFor(() => expect(btn('Apply settings').disabled).toBe(false));
    fireEvent.change(editor, { target: { value: editor.value + '\n' } });
    expect(btn('Apply settings').disabled).toBe(true);
  });

  it('a rejected dry run shows the server’s message and enables nothing', async () => {
    const b = systemBackend();
    b.on('PATCH', SRECONFIG_PATH, apiError(422, 'Invalid', 'repositories[0].url: credentials must not appear in the URL'));
    open(b);
    const editor = (await screen.findByLabelText('Settings (YAML)')) as HTMLTextAreaElement;
    await waitFor(() => expect(editor.value).toContain('enabled: true'));
    fireEvent.change(editor, { target: { value: editor.value.replace('enabled: true', 'enabled: false') } });
    await waitFor(() => expect(btn('Check changes (dry run)').disabled).toBe(false));
    fireEvent.click(btn('Check changes (dry run)'));
    await screen.findByText(/credentials must not appear in the URL/);
    expect(btn('Apply settings').disabled).toBe(true);
  });

  it('tells the viewer that applying needs permission to update sreconfigs', async () => {
    open(systemBackend());
    expect((await screen.findByRole('region', { name: 'Settings editor' })).textContent).toContain('Applying needs permission to update sreconfigs');
  });
});

const todayIso = (offsetMs = 0) => new Date(Date.now() - offsetMs).toISOString();

describe('health sections (T6.8)', () => {
  it('shows proposal health: open counts by type, flagged in the last 24 hours, and the quota', async () => {
    const b = systemBackend();
    b.on('GET', PROPOSALS, {
      items: [
        riskyView(proposal({ name: 'a', created: todayIso(1000) }), [{ reason: 'Secret', request: 0, explanation: 'touches a Secret' }]),
        riskyView(proposal({ name: 'b', created: todayIso(2 * 24 * 3600 * 1000) }), [{ reason: 'Secret', request: 0, explanation: 'touches a Secret' }]),
        view(proposal({ name: 'c', created: todayIso(3000), status: { execution: { phase: 'Executed' } } })),
        view(proposal({ name: 'd', created: todayIso(4000), spec: { type: 'Git', git: { repository: 'r', baseSHA: 'a'.repeat(40), edits: [] }, riskExplanation: 'scary' } })),
      ],
    });
    b.on('GET', QUOTAS, { items: [{ metadata: { name: 'proposals' }, status: { hard: { 'count/sreproposals.kaddie.org': '200' }, used: { 'count/sreproposals.kaddie.org': '42' } } }] });
    open(b);
    const sec = await screen.findByRole('region', { name: 'Proposal health' });
    await waitFor(() => expect(sec.textContent).toContain('Api: 2'));
    expect(sec.textContent).toContain('Git: 1');
    expect(sec.textContent).toContain('1 flagged by kaddie-ui’s evaluation');
    expect(sec.textContent).toContain('Secret: 1');
    await waitFor(() => expect(screen.getByRole('region', { name: 'Proposal quota' }).textContent).toContain('42 of 200 in quota proposals'));
  });

  it('shows session health from the session summaries', async () => {
    const mk = (id: string, over: Partial<SessionSummary>) => summary({ id, createdAt: todayIso(5000), lastActivityAt: todayIso(1000), ...over });
    const b = systemBackend();
    b.on('GET', '/api/sessions', {
      sessions: [
        mk('s1', { source: 'Human', currentRun: { id: 'r', state: 'Running', attempt: 1, queuedBy: 'Human', queuedAt: todayIso(2000), firstClaimSeq: 1 } }),
        mk('s2', { source: 'Trigger', currentRun: { id: 'r', state: 'Queued', attempt: 1, queuedBy: 'Trigger', queuedAt: todayIso(2000), firstClaimSeq: 0 } }),
        mk('s3', { source: 'Trigger', lastRun: { id: 'r', outcome: 'Aborted', reason: 'Halted', endedAt: todayIso(3000), summary: 's' } }),
        mk('s4', { source: 'Human', createdAt: todayIso(3 * 24 * 3600 * 1000), lastActivityAt: todayIso(2 * 24 * 3600 * 1000) }),
      ],
    });
    open(b);
    const sec = await screen.findByRole('region', { name: 'Session health' });
    await waitFor(() => expect(sec.textContent).toContain('Sessions with activity today (UTC): 3'));
    expect(sec.textContent).toContain('Runs active: 1');
    expect(sec.textContent).toContain('Runs queued: 1');
    expect(sec.textContent).toContain('Trigger: 2');
    expect(sec.textContent).toContain('Human: 1');
    expect(sec.textContent).toContain('Aborted: Halted: 1');
  });

  it('shows trigger health: by mode, invalid triggers with their messages, fires and suppressions', async () => {
    const b = systemBackend();
    b.on('GET', TRIGGERS, {
      items: [
        { metadata: { name: 't1' }, spec: { mode: 'Active' }, status: { firedToday: 3, suppressedToday: { Cooldown: 2 }, conditions: [{ type: 'Valid', status: 'True' }] } },
        { metadata: { name: 't2' }, spec: { mode: 'Shadow' }, status: { firedToday: 1, conditions: [{ type: 'Valid', status: 'False', message: 'when: undefined field' }] } },
      ],
    });
    open(b);
    const sec = await screen.findByRole('region', { name: 'Trigger health' });
    await waitFor(() => expect(sec.textContent).toContain('Active: 1'));
    expect(sec.textContent).toContain('Shadow: 1');
    expect(sec.textContent).toContain('Fires today: 4');
    expect(sec.textContent).toContain('Cooldown: 2');
    expect(sec.textContent).toContain('t2: when: undefined field');
  });

  it('says triggers are not available when the SRETrigger API is not served, and pausing still works', async () => {
    const b = systemBackend();
    b.on('GET', TRIGGERS, kubeNotFound('the server could not find the requested resource'));
    open(b);
    const sec = await screen.findByRole('region', { name: 'Trigger health' });
    await waitFor(() => expect(sec.textContent).toContain('Triggers are not available here'));
    expect(btn('Pause triggers')).toBeTruthy();
  });

  it('component readiness says so when the viewer can’t read Deployments in kaddie-system, and lists them when they can', async () => {
    const b = systemBackend();
    b.on('GET', DEPLOYMENTS, kubeForbidden('list', 'deployments', 'apps', 'kaddie-system'));
    open(b);
    await screen.findByText(/You can’t read Deployments in kaddie-system/);
    const sec = screen.getByRole('region', { name: 'Component readiness' });
    expect(sec.textContent).toContain('You lack list on deployments.apps in kaddie-system');
  });

  it('lists component readiness', async () => {
    const b = systemBackend();
    b.on('GET', DEPLOYMENTS, { items: [{ metadata: { name: 'kaddie-ui' }, spec: { replicas: 2 }, status: { readyReplicas: 1 } }] });
    open(b);
    const sec = await screen.findByRole('region', { name: 'Component readiness' });
    await waitFor(() => expect(sec.textContent).toContain('kaddie-ui: 1 of 2 ready'));
  });

  it('a failed section shows its error with Retry and does not blank the others', async () => {
    const b = systemBackend();
    b.on('GET', PROPOSALS, apiError(502, 'UpstreamError', 'apiserver down'));
    open(b);
    const sec = await screen.findByRole('region', { name: 'Proposal health' });
    await waitFor(() => expect(within(sec).getByRole('button', { name: 'Retry' })).toBeTruthy());
    expect(screen.getByRole('region', { name: 'Kill switch' })).toBeTruthy();
  });
});

describe('runbook (T6.8)', () => {
  it('the System page links to the break-glass runbook, which renders the shipped text with copyable commands', async () => {
    open(systemBackend());
    fireEvent.click(await screen.findByRole('link', { name: 'Break-glass runbook' }));
    expect(await screen.findByRole('heading', { level: 1, name: 'Break-glass runbook' })).toBeTruthy();
    for (const l of ['L1', 'L2', 'L3', 'L4', 'L5', 'L6']) expect(screen.getByRole('heading', { level: 2, name: new RegExp(`^${l}\\.`) })).toBeTruthy();
    expect(document.body.textContent).toContain('kubectl patch sreconfig default --type merge');
    expect(screen.getAllByRole('button', { name: /^Copy command/ }).length).toBeGreaterThanOrEqual(6);
  });

  it('the runbook renders nothing it did not parse as text: no links, images or markup', async () => {
    const { container } = open(systemBackend(), '/system/runbook');
    await screen.findByRole('heading', { level: 1, name: 'Break-glass runbook' });
    expect(container.querySelector('main a, main img, main script')).toBeNull();
  });
});

describe('accessibility (WCAG 2.1 AA, ui §11)', () => {
  const opts = {
    runOnly: { type: 'tag' as const, values: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'] },
    // jsdom has no layout or paint, so contrast can't be computed here; the Playwright check covers it.
    rules: { 'color-contrast': { enabled: false } },
  };

  it('WCAG 2.1 AA: the system view, with every section loaded, has no automated violations', async () => {
    const b = systemBackend(config('ExecutionPaused', { triggersPaused: true }));
    b.on('GET', TRIGGERS, { items: [{ metadata: { name: 't2' }, spec: { mode: 'Shadow' }, status: { conditions: [{ type: 'Valid', status: 'False', message: 'bad' }] } }] });
    b.on('GET', DEPLOYMENTS, { items: [{ metadata: { name: 'kaddie-ui' }, spec: { replicas: 1 }, status: { readyReplicas: 1 } }] });
    b.on('GET', PROPOSALS, { items: [riskyView(proposal({ name: 'a' }), [{ reason: 'Secret', request: 0, explanation: 'touches a Secret' }])] });
    const { container } = open(b);
    await screen.findByText('Component readiness');
    await waitFor(() => expect(container.textContent).toContain('kaddie-ui: 1 of 1 ready'));
    await waitFor(() => expect(container.textContent).toContain('t2: bad'));
    await waitFor(() => expect(btn('Halt').disabled).toBe(false));
    const results = await axe.run(container, opts);
    expect(results.violations.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(' ')).join('; ')})`)).toEqual([]);
  });

  it('WCAG 2.1 AA: the system view with the Halt dialog open has no automated violations', async () => {
    const { container } = open(systemBackend());
    fireEvent.click(await enabledButton('Halt'));
    await screen.findByRole('dialog');
    const results = await axe.run(container, opts);
    expect(results.violations.map((v) => `${v.id}: ${v.help}`)).toEqual([]);
  });
});
