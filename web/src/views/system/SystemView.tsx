import { useCallback, useEffect, useState } from 'react';

import { PermissionError } from '../../api/errors';
import { AppLink } from '../../components/AppLink';
import { CopyLink } from '../../components/CopyLink';
import { ErrorNotice } from '../../components/ErrorNotice';
import { Forbidden } from '../../components/Forbidden';
import { useSreMode } from '../../components/ModeBanner';
import { Text } from '../../components/Text';
import { routes } from '../../routes';
import { useK8sApi, useServices } from '../../services';
import { readConfig, type ConfigState } from './config';
import { ComponentHealth, ProposalHealth, SessionHealth, TriggerHealth } from './Health';
import { KillSwitch } from './KillSwitch';
import { SettingsEditor } from './SettingsEditor';

function Settings({ config, expirySeconds }: { config: ConfigState; expirySeconds: number }) {
  if (config.status === 'loading') return <p aria-busy="true">Reading SREConfig…</p>;
  if (config.status === 'missing') {
    return (
      <p role="note">
        <strong>SREConfig/default does not exist, so the system is treated as Halted.</strong> The chart never creates it. The installer creates it
        when ready to enable the system; the command is in the banner above.
      </p>
    );
  }
  if (config.status === 'unreadable') {
    return (
      <div role="note">
        <p>
          <strong>SREConfig can’t be read with your permissions, so the system is treated as Halted</strong> and nothing here can show its mode.
        </p>
        {config.error instanceof PermissionError ? <Forbidden error={config.error} /> : <ErrorNotice error={config.error} doing="read SREConfig" />}
      </div>
    );
  }
  const spec = config.config.spec ?? {};
  const repos = Array.isArray(spec.repositories) ? spec.repositories : [];
  return (
    <>
      <dl className="config-fields">
        <dt>Mode</dt>
        <dd>{spec.mode ?? 'Halted'}</dd>
        <dt>Reason</dt>
        <dd>{spec.reason ? <Text value={spec.reason} /> : <span className="muted">none</span>}</dd>
        <dt>Changed by</dt>
        <dd>{spec.changedBy ? <Text value={spec.changedBy} /> : <span className="muted">nobody</span>}</dd>
        <dt>Triggers paused</dt>
        <dd>{spec.triggersPaused ? 'Yes' : 'No'}</dd>
        <dt>Direct API proposals</dt>
        <dd>{spec.api?.enabled === false ? 'api.enabled is false' : 'api.enabled is true'}</dd>
        <dt>Proposal expiry</dt>
        <dd>{expirySeconds > 0 ? `${expirySeconds} seconds (the chart’s proposals.expirySeconds)` : 'Never (the chart’s default)'}</dd>
      </dl>
      <h3>Registered repositories</h3>
      {repos.length === 0 ? (
        <p className="muted">None registered.</p>
      ) : (
        <ul>
          {repos.map((r, i) => {
            const repo = (typeof r === 'object' && r !== null ? r : {}) as Record<string, unknown>;
            const strs = (v: unknown) => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []);
            const deploy = Array.isArray(repo.deployPaths) ? repo.deployPaths : [];
            return (
              <li key={i}>
                <Text value={`${String(repo.name ?? '')} ${String(repo.url ?? '')} (branch ${String(repo.targetBranch ?? '')})`} />
                <br />
                Protected paths: <Text value={strs(repo.protectedPaths).join(', ') || 'none'} />
                <br />
                Deploy paths:{' '}
                <Text
                  value={
                    deploy
                      .map((d) => (typeof d === 'object' && d !== null ? `${String((d as Record<string, unknown>).name ?? '')}=${String((d as Record<string, unknown>).path ?? '')}` : ''))
                      .filter(Boolean)
                      .join(', ') || 'none'
                  }
                />
              </li>
            );
          })}
        </ul>
      )}
    </>
  );
}

export function SystemView() {
  const k8s = useK8sApi();
  const { auth } = useServices();
  const { refresh: refreshMode } = useSreMode();
  const [config, setConfig] = useState<ConfigState>({ status: 'loading' });
  const [expiry, setExpiry] = useState(0);

  const reload = useCallback(async (): Promise<ConfigState> => {
    const s = await readConfig(k8s);
    setConfig(s);
    void refreshMode();
    return s;
  }, [k8s, refreshMode]);

  useEffect(() => {
    void reload();
    void auth.loadConfig().then(
      (c) => setExpiry(c.proposalExpirySeconds),
      () => undefined,
    );
  }, [reload, auth]);

  return (
    <div className="view system-view">
      <h1>System</h1>
      <p>
        <CopyLink to={routes.system()} /> <AppLink to={routes.runbook()}>Break-glass runbook</AppLink>
      </p>
      <section aria-label="Mode and settings">
        <h2>Mode and settings</h2>
        <Settings config={config} expirySeconds={expiry} />
      </section>
      <KillSwitch config={config} reload={reload} />
      <SettingsEditor config={config} reload={reload} />
      <ProposalHealth expirySeconds={expiry} />
      <SessionHealth />
      <TriggerHealth />
      <ComponentHealth />
    </div>
  );
}
