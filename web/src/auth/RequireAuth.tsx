import type { ReactNode } from 'react';
import { useLocation } from 'react-router-dom';

import { useAuth } from './AuthProvider';
import { SignIn } from './SignIn';

export function RequireAuth({ children }: { children: ReactNode }) {
  const { signedIn } = useAuth();
  const loc = useLocation();
  if (signedIn) return <>{children}</>;
  const search = new URLSearchParams(loc.search);
  search.delete('login_hint');
  const q = search.toString();
  return <SignIn returnTo={loc.pathname + (q ? `?${q}` : '')} />;
}
