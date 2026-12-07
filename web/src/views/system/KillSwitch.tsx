import { useId, useState } from 'react';

import { ApiError } from '../../api/errors';
import { Dialog } from '../../components/Dialog';
import { ErrorNotice } from '../../components/ErrorNotice';
import { PermissionGate } from '../../components/PermissionGate';
import { Text } from '../../components/Text';
import { useAuth } from '../../auth/AuthProvider';
import { useK8sApi } from '../../services';
import { SRECONFIG_CHECK, type ConfigState } from './config';

type Target = 'ExecutionPaused' | 'Halted' | 'Enabled';

const MODES: { target: Target; button: string; effect: string }[] = [
  {
    target: 'ExecutionPaused',
    button: 'Pause execution',
    effect: 'Executors refuse to act on any proposal. The agent may still reason and propose, and sessions continue.',
  },
  {
    target: 'Halted',
    button: 'Halt',
    effect:
      'Everything stops except reading history: in-flight runs will be aborted, the agent makes no LLM calls, no session or run starts, no trigger fires, kaddie-tools refuses every call and executors refuse every proposal.',
  },
  {
    target: 'Enabled',
    button: 'Resume',
    effect: 'Everything runs normally again. Nothing restarts by itself: aborted runs stay aborted, and triggers fire on their next match.',
  },
];

type Dlg = null | { kind: 'mode'; target: Target } | { kind: 'triggers'; paused: boolean };

export interface KillSwitchProps {
  config: ConfigState;
  reload: () => Promise<ConfigState>;
}

export function KillSwitch({ config, reload }: KillSwitchProps) {
  const k8s = useK8sApi();
  const { whoami } = useAuth();
  const [dlg, setDlg] = useState<Dlg>(null);
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const reasonId = useId();

  const current = config.status === 'ready' ? (config.config.spec?.mode ?? 'Halted') : 'Halted';
  const triggersPaused = config.status === 'ready' && config.config.spec?.triggersPaused === true;
  const username = whoami?.username ?? '';

  const blockedFor = (t: Target): string | undefined => {
    if (config.status === 'missing') return 'SREConfig/default does not exist. The installer creates it.';
    if (config.status === 'loading') return 'Reading SREConfig…';
    if (t === 'Enabled' && config.status === 'unreadable') return 'Resume stays off: SREConfig can’t be read with your permissions, so the system is treated as Halted.';
    if (config.status === 'ready' && current === t) return `The system is already ${t}.`;
    return undefined;
  };

  const open = async (d: NonNullable<Dlg>) => {
    setNotice(null);
    setError(null);
    setReason('');
    if (d.kind === 'mode' && d.target === 'Enabled') {
      const s = await reload();
      if (s.status !== 'ready') {
        setNotice('Resume stays off: SREConfig could not be read again, so the system is treated as Halted.');
        return;
      }
    }
    setDlg(d);
  };

  const apply = async () => {
    if (!dlg) return;
    setBusy(true);
    setError(null);
    try {
      if (dlg.kind === 'mode') {
        await k8s.patchSreConfig({ spec: { mode: dlg.target, reason: reason.trim(), changedBy: username } });
        setNotice(`Mode set to ${dlg.target} as ${username}.`);
      } else {
        await k8s.patchSreConfig({ spec: { triggersPaused: dlg.paused } });
        setNotice(dlg.paused ? 'Triggers paused.' : 'Triggers resumed.');
      }
      setDlg(null);
      await reload();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the change failed'));
    } finally {
      setBusy(false);
    }
  };

  const target = dlg?.kind === 'mode' ? MODES.find((m) => m.target === dlg.target) : undefined;
  const canSubmitMode = reason.trim() !== '' && username !== '' && !busy;

  return (
    <section aria-label="Kill switch">
      <h2>Kill switch</h2>
      <p className="muted">Each change needs permission to patch sreconfigs. The UI never changes the mode without a reason, and always records you as changedBy.</p>
      <div className="kill-switch-buttons">
        {MODES.map((m) => (
          <span key={m.target} className="action">
            <PermissionGate check={SRECONFIG_CHECK} {...(blockedFor(m.target) ? { blockedBy: blockedFor(m.target) as string } : {})}>
              {(g) => (
                <button type="button" disabled={g.disabled} aria-describedby={g.describedBy} onClick={() => void open({ kind: 'mode', target: m.target })}>
                  {m.button}
                </button>
              )}
            </PermissionGate>
          </span>
        ))}
      </div>
      <h3>Triggers</h3>
      <p>
        {triggersPaused
          ? 'Triggers are paused: no automatic session starts, and people can still start sessions.'
          : 'Triggers are running. Pausing them stops automatic sessions while people can still start sessions.'}
      </p>
      <span className="action">
        <PermissionGate
          check={SRECONFIG_CHECK}
          {...(config.status === 'missing'
            ? { blockedBy: 'SREConfig/default does not exist. The installer creates it.' }
            : triggersPaused && config.status !== 'ready'
              ? { blockedBy: 'SREConfig can’t be read.' }
              : {})}
        >
          {(g) => (
            <button
              type="button"
              disabled={g.disabled}
              aria-describedby={g.describedBy}
              onClick={() => void open({ kind: 'triggers', paused: !triggersPaused })}
            >
              {triggersPaused ? 'Resume triggers' : 'Pause triggers'}
            </button>
          )}
        </PermissionGate>
      </span>
      {notice ? <p role="status">{notice}</p> : null}

      {dlg ? (
        <Dialog
          title={dlg.kind === 'mode' ? `${target?.button ?? ''}: set the mode to ${dlg.target}` : dlg.paused ? 'Pause triggers' : 'Resume triggers'}
          onCancel={() => setDlg(null)}
          actions={
            <>
              <button type="button" onClick={() => setDlg(null)}>
                Cancel
              </button>
              <button
                type="button"
                className="primary"
                disabled={dlg.kind === 'mode' ? !canSubmitMode : busy}
                onClick={() => void apply()}
              >
                {dlg.kind === 'mode' ? (target?.button ?? 'Apply') : dlg.paused ? 'Pause triggers' : 'Resume triggers'}
              </button>
            </>
          }
        >
          {dlg.kind === 'mode' ? (
            <>
              <p>{target?.effect}</p>
              <div className="field">
                <label htmlFor={reasonId}>Reason (required)</label>
                <textarea id={reasonId} value={reason} rows={3} maxLength={1024} onChange={(e) => setReason(e.target.value)} />
              </div>
              <p className="muted">
                Recorded as changedBy: {username ? <Text value={username} /> : 'unknown, so this can’t be applied yet'}.
              </p>
            </>
          ) : dlg.paused ? (
            <p>Automatic sessions stop: no trigger evaluates, fires or writes an instance. Human sessions continue. Only triggersPaused is changed.</p>
          ) : (
            <p>
              Triggers evaluate again. Instances already firing stay firing, and conditions that turned true meanwhile fire on their next
              evaluation. Only triggersPaused is changed.
            </p>
          )}
          {error ? <ErrorNotice error={error} doing="change SREConfig" /> : null}
        </Dialog>
      ) : null}
    </section>
  );
}
