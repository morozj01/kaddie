import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';

import { ApiError } from '../../api/errors';
import type { SreConfig } from '../../api/k8s';
import { useK8sApi } from '../../services';

export type KillSwitchMode = 'Enabled' | 'ExecutionPaused' | 'Halted';

export type SreModeState =
  | { status: 'loading' }
  | { status: 'ready'; mode: KillSwitchMode; reason: string; changedBy: string; triggersPaused: boolean }
  | { status: 'missing' }
  | { status: 'unreadable'; error: ApiError };

export type EffectiveMode = KillSwitchMode | 'Unknown';

export function effectiveMode(s: SreModeState): EffectiveMode {
  switch (s.status) {
    case 'loading':
      return 'Unknown';
    case 'ready':
      return s.mode;
    default:
      return 'Halted';
  }
}

function fromConfig(c: SreConfig): SreModeState {
  const m = c.spec?.mode;
  const mode: KillSwitchMode = m === 'Enabled' || m === 'ExecutionPaused' ? m : 'Halted';
  return {
    status: 'ready',
    mode,
    reason: c.spec?.reason ?? '',
    changedBy: c.spec?.changedBy ?? '',
    triggersPaused: c.spec?.triggersPaused === true,
  };
}

export interface ModeContextValue {
  state: SreModeState;
  effective: EffectiveMode;
  refresh: () => Promise<SreModeState>;
}

const ModeContext = createContext<ModeContextValue | null>(null);

const POLL_MS = 30_000;

export function ModeProvider({ children }: { children: ReactNode }) {
  const k8s = useK8sApi();
  const [state, setState] = useState<SreModeState>({ status: 'loading' });
  const live = useRef(true);

  const refresh = useCallback(async (): Promise<SreModeState> => {
    let next: SreModeState;
    try {
      next = fromConfig(await k8s.getSreConfig());
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) next = { status: 'missing' };
      else next = { status: 'unreadable', error: e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed') };
    }
    if (live.current) setState(next);
    return next;
  }, [k8s]);

  useEffect(() => {
    live.current = true;
    void refresh();
    const t = setInterval(() => void refresh(), POLL_MS);
    return () => {
      live.current = false;
      clearInterval(t);
    };
  }, [refresh]);

  const value = useMemo(() => ({ state, effective: effectiveMode(state), refresh }), [state, refresh]);
  return <ModeContext.Provider value={value}>{children}</ModeContext.Provider>;
}

export function useSreMode(): ModeContextValue {
  const v = useContext(ModeContext);
  if (!v) throw new Error('useSreMode outside ModeProvider');
  return v;
}

