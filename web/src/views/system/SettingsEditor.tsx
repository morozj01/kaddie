import { useEffect, useId, useMemo, useState } from 'react';

import { ApiError } from '../../api/errors';
import type { FieldChange } from '../../api/exec';
import { ErrorNotice } from '../../components/ErrorNotice';
import { PermissionGate } from '../../components/PermissionGate';
import { Text } from '../../components/Text';
import { useK8sApi } from '../../services';
import { SRECONFIG_CHECK, type ConfigState } from './config';
import { fieldChanges, mergeDiff, parseSettings, settingsOf, toYaml } from './settings';

interface Checked {
  text: string;
  patch: Record<string, unknown>;
  changes: FieldChange[];
}

const json = (v: unknown) => JSON.stringify(v) ?? '';

export interface SettingsEditorProps {
  config: ConfigState;
  reload: () => Promise<ConfigState>;
}

export function SettingsEditor({ config, reload }: SettingsEditorProps) {
  const k8s = useK8sApi();
  const base = useMemo(() => (config.status === 'ready' ? settingsOf(config.config.spec) : null), [config]);
  const [text, setText] = useState('');
  const [loadedFor, setLoadedFor] = useState<string | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const [checked, setChecked] = useState<Checked | null>(null);
  const [error, setError] = useState<ApiError | null>(null);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<string | null>(null);
  const areaId = useId();
  const helpId = useId();

  const version = config.status === 'ready' ? (config.config.metadata?.resourceVersion ?? '') : null;
  useEffect(() => {
    if (base === null || version === loadedFor) return;
    setText(toYaml(base));
    setLoadedFor(version);
    setChecked(null);
  }, [base, version, loadedFor]);

  const plan = (): { patch: Record<string, unknown> } | null => {
    if (base === null) return null;
    const parsed = parseSettings(text);
    if (!parsed.ok) {
      setProblem(parsed.error);
      return null;
    }
    setProblem(null);
    return { patch: mergeDiff(base, parsed.settings) as Record<string, unknown> };
  };

  const check = async () => {
    setError(null);
    setDone(null);
    setChecked(null);
    const p = plan();
    if (!p || base === null) return;
    if (Object.keys(p.patch).length === 0) {
      setChecked({ text, patch: p.patch, changes: [] });
      return;
    }
    setBusy(true);
    try {
      const result = await k8s.patchSreConfig({ spec: p.patch }, { dryRun: true });
      setChecked({ text, patch: p.patch, changes: fieldChanges(base, settingsOf(result.spec)) });
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the dry run failed'));
    } finally {
      setBusy(false);
    }
  };

  const apply = async () => {
    if (!checked || checked.text !== text || Object.keys(checked.patch).length === 0) return;
    setBusy(true);
    setError(null);
    try {
      await k8s.patchSreConfig({ spec: checked.patch });
      setDone('Settings applied.');
      setChecked(null);
      await reload();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'applying failed'));
    } finally {
      setBusy(false);
    }
  };

  if (base === null) {
    return (
      <section aria-label="Settings editor">
        <h2>Edit settings</h2>
        <p role="note">The settings can’t be edited until SREConfig/default can be read and exists.</p>
      </section>
    );
  }

  const fresh = checked !== null && checked.text === text;
  return (
    <section aria-label="Settings editor">
      <h2>Edit settings</h2>
      <p id={helpId} className="muted">
        This edits the settings fields only: api and repositories. It never sends mode, reason, changedBy or triggersPaused. Check the changes
        with a dry run, read the diff, then apply. Applying needs permission to update sreconfigs (verb patch).
      </p>
      <div className="field">
        <label htmlFor={areaId}>Settings (YAML)</label>
        <textarea
          id={areaId}
          className="yaml-editor"
          rows={14}
          spellCheck={false}
          value={text}
          aria-describedby={helpId}
          aria-invalid={problem !== null}
          onChange={(e) => {
            setText(e.target.value);
            setProblem(null);
            setDone(null);
          }}
        />
      </div>
      {problem ? (
        <p role="alert" className="field-error">
          <Text value={problem} />
        </p>
      ) : null}
      <div className="action">
        <PermissionGate check={SRECONFIG_CHECK}>
          {(g) => (
            <>
              <button type="button" disabled={g.disabled || busy} aria-describedby={g.describedBy} onClick={() => void check()}>
                Check changes (dry run)
              </button>{' '}
              <button
                type="button"
                className="primary"
                disabled={g.disabled || busy || !fresh || (checked?.changes.length ?? 0) === 0}
                aria-describedby={g.describedBy}
                onClick={() => void apply()}
              >
                Apply settings
              </button>
            </>
          )}
        </PermissionGate>
      </div>
      {error ? <ErrorNotice error={error} doing="check or apply the settings" /> : null}
      {fresh && checked ? (
        checked.changes.length === 0 ? (
          <p role="status">No changes: the settings already read this way.</p>
        ) : (
          <div role="status">
            <p>The server’s dry run would change these fields:</p>
            <table className="diff-table">
              <caption className="visually-hidden">Settings fields the dry run changes</caption>
              <thead>
                <tr>
                  <th scope="col">Field</th>
                  <th scope="col">Before</th>
                  <th scope="col">After</th>
                </tr>
              </thead>
              <tbody>
                {checked.changes.map((c, i) => (
                  <tr key={i}>
                    <th scope="row">
                      <Text value={c.path} />
                    </th>
                    <td>{c.before === undefined ? <span className="muted">(added)</span> : <Text value={json(c.before)} />}</td>
                    <td>{c.after === undefined ? <span className="muted">(removed)</span> : <Text value={json(c.after)} />}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      ) : null}
      {done ? <p role="status">{done}</p> : null}
    </section>
  );
}
