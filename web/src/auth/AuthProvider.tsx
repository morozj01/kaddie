import { createContext, useCallback, useContext, useEffect, useMemo, useState, useSyncExternalStore, type ReactNode } from 'react';

import type { WhoAmI } from '../api/types';
import { useApi, useServices } from '../services';

export interface AuthContextValue {
  signedIn: boolean;
  whoami: WhoAmI | null;
  signOut: () => Promise<void>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const { tokens, auth } = useServices();
  const api = useApi();
  const current = useSyncExternalStore(tokens.subscribe, tokens.snapshot);
  const idToken = current?.idToken ?? null;
  const [whoami, setWhoami] = useState<WhoAmI | null>(null);

  useEffect(() => {
    void auth.resume();
  }, [auth]);

  useEffect(() => {
    if (!idToken) {
      setWhoami(null);
      return;
    }
    let live = true;
    api.get<WhoAmI>('/api/whoami').then(
      (w) => live && setWhoami(w),
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [api, idToken]);

  const signOut = useCallback(() => auth.signOut(), [auth]);
  const value = useMemo(() => ({ signedIn: idToken !== null, whoami, signOut }), [idToken, whoami, signOut]);
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const v = useContext(AuthContext);
  if (!v) throw new Error('useAuth outside AuthProvider');
  return v;
}
