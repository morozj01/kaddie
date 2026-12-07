export interface Tokens {
  idToken: string;
  refreshToken?: string;
  expiresAtMs: number;
}

export type SignedOutReason = 'expired' | 'signed-out';

const KEY = 'kaddie.tokens';

function parse(raw: string | null): Tokens | null {
  if (!raw) return null;
  try {
    const v: unknown = JSON.parse(raw);
    if (typeof v !== 'object' || v === null) return null;
    const t = v as Record<string, unknown>;
    if (typeof t.idToken !== 'string' || t.idToken === '' || typeof t.expiresAtMs !== 'number') return null;
    return {
      idToken: t.idToken,
      expiresAtMs: t.expiresAtMs,
      ...(typeof t.refreshToken === 'string' && t.refreshToken !== '' ? { refreshToken: t.refreshToken } : {}),
    };
  } catch {
    return null;
  }
}

export class TokenStore {
  private tokens: Tokens | null;
  private reason: SignedOutReason | null = null;
  private readonly listeners = new Set<() => void>();

  constructor(private readonly storage: Storage | null) {
    this.tokens = parse(storage?.getItem(KEY) ?? null);
  }

  get(): Tokens | null {
    return this.tokens;
  }

  idToken(): string | null {
    return this.tokens?.idToken ?? null;
  }

  signedOutReason(): SignedOutReason | null {
    return this.reason;
  }

  set(t: Tokens): void {
    this.tokens = t;
    this.reason = null;
    this.storage?.setItem(KEY, JSON.stringify(t));
    this.emit();
  }

  clear(reason: SignedOutReason = 'signed-out'): void {
    this.tokens = null;
    this.reason = reason;
    this.storage?.removeItem(KEY);
    this.emit();
  }

  requireSignIn(): void {
    if (this.tokens) this.clear('expired');
  }

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  };

  snapshot = (): Tokens | null => this.tokens;

  private emit(): void {
    for (const fn of [...this.listeners]) fn();
  }
}
