import { PermissionError } from '../../api/errors';
import { Forbidden } from '../Forbidden';
import { Text } from '../Text';
import { useSreMode, type SreModeState } from './mode';

const INSTALL_HINT = `kubectl apply -f - <<'YAML'
apiVersion: kaddie.org/v1alpha1
kind: SREConfig
metadata:
  name: default
spec:
  mode: Enabled
  reason: "Enabled after review"
YAML`;

export function haltedReason(s: SreModeState): string | null {
  switch (s.status) {
    case 'loading':
      return 'Checking the system mode…';
    case 'missing':
      return 'SREConfig/default is missing, so the system is treated as Halted.';
    case 'unreadable':
      return 'The system mode can’t be read with your permissions, so it is treated as Halted.';
    case 'ready':
      return s.mode === 'Halted' ? `The system is Halted${s.reason ? `: ${s.reason}` : ''}.` : null;
  }
}

function ModeLine({ s }: { s: Extract<SreModeState, { status: 'ready' }> }) {
  return (
    <>
      <strong>{s.mode === 'Halted' ? 'Halted' : 'Execution paused'}</strong>
      {s.reason ? (
        <>
          : <Text value={s.reason} />
        </>
      ) : null}
      {s.changedBy ? (
        <>
          {' '}
          (changed by <Text value={s.changedBy} />)
        </>
      ) : null}
    </>
  );
}

export function ModeBanner() {
  const { state } = useSreMode();
  switch (state.status) {
    case 'loading':
      return null;
    case 'missing':
      return (
        <div className="banner banner-halted" role="status">
          <p>
            <strong>Halted:</strong> SREConfig/default does not exist. A missing SREConfig means Halted: history stays
            readable, and starting or continuing sessions is refused.
          </p>
          <p>The chart never creates it. To enable the system, the installer runs:</p>
          <pre className="install-hint">{INSTALL_HINT}</pre>
        </div>
      );
    case 'unreadable':
      return (
        <div className="banner banner-halted" role="status">
          <p>
            <strong>The system mode can&apos;t be confirmed.</strong> It is treated as Halted: no Execute or Resume control
            is enabled.
          </p>
          {state.error instanceof PermissionError ? (
            <Forbidden error={state.error} />
          ) : (
            <p>
              Reading SREConfig failed: <Text value={`${state.error.code} ${state.error.message}`} />
            </p>
          )}
        </div>
      );
    case 'ready':
      return (
        <>
          {state.mode !== 'Enabled' ? (
            <div className={`banner ${state.mode === 'Halted' ? 'banner-halted' : 'banner-paused'}`} role="status">
              <ModeLine s={state} />
            </div>
          ) : null}
          {state.triggersPaused ? (
            <div className="banner banner-paused" role="status">
              <strong>Triggers are paused:</strong> nothing automatic will fire.
            </div>
          ) : null}
        </>
      );
  }
}
