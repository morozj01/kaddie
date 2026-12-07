import type { FetchFn } from '../api/client';
import { ApiError, errorFromResponse } from '../api/errors';
import type { PublicConfig } from '../api/types';
import { CALLBACK_PATH, safeReturnTo } from '../routes';
import { newPkce } from './pkce';
import type { TokenStore, Tokens } from './tokens';

const PENDING_KEY = 'kaddie.pkce';

interface Pending {
  state: string;
  nonce: string;
  verifier: string;
  redirectURI: string;
  returnTo: string;
}

export interface AuthDeps {
  tokens: TokenStore;
  storage: Storage | null;
  fetchFn?: FetchFn;
  navigate?: (url: string) => void;
  origin?: () => string;
  now?: () => number;
}

const REFRESH_LEAD_MS = 60_000;

const defaultFetch: FetchFn = (input, init) => fetch(input, init);

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null;

function parseExpiryMs(expiresAt: unknown): number {
  if (typeof expiresAt === 'number' && Number.isFinite(expiresAt) && expiresAt > 0) return expiresAt * 1000;
  throw new ApiError(502, 'BadTokenResponse', 'the sign-in response had no expiry');
}

function tokensFrom(body: unknown): Tokens {
  if (!isObj(body) || typeof body.idToken !== 'string' || body.idToken === '') {
    throw new ApiError(502, 'BadTokenResponse', 'the sign-in response had no token');
  }
  return {
    idToken: body.idToken,
    expiresAtMs: parseExpiryMs(body.expiresAt),
    ...(typeof body.refreshToken === 'string' && body.refreshToken !== '' ? { refreshToken: body.refreshToken } : {}),
  };
}

function httpUrl(raw: string): string | null {
  try {
    const u = new URL(raw);
    return u.protocol === 'https:' || u.protocol === 'http:' ? u.toString() : null;
  } catch {
    return null;
  }
}

export class AuthController {
  private readonly tokens: TokenStore;
  private readonly storage: Storage | null;
  private readonly fetchFn: FetchFn;
  private readonly navigate: (url: string) => void;
  private readonly origin: () => string;
  private readonly now: () => number;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private config: Promise<PublicConfig> | undefined;
  private refreshing: Promise<boolean> | undefined;

  constructor(d: AuthDeps) {
    this.tokens = d.tokens;
    this.storage = d.storage;
    this.fetchFn = d.fetchFn ?? defaultFetch;
    this.navigate = d.navigate ?? ((url) => window.location.assign(url));
    this.origin = d.origin ?? (() => window.location.origin);
    this.now = d.now ?? (() => Date.now());
    this.tokens.subscribe(() => this.schedule());
    this.schedule();
  }

  loadConfig(): Promise<PublicConfig> {
    this.config ??= this.getJson<PublicConfig>('/api/config').catch((e: unknown) => {
      this.config = undefined;
      throw e;
    });
    return this.config;
  }

  async startSignIn(returnTo: string, loginHint?: string): Promise<void> {
    const cfg = await this.loadConfig();
    const endpoint = httpUrl(cfg.authorizationEndpoint);
    if (!endpoint) throw new ApiError(503, 'SignInUnavailable', 'the sign-in service has no authorization endpoint');
    const pkce = await newPkce();
    const redirectURI = this.origin() + CALLBACK_PATH;
    const pending: Pending = {
      state: pkce.state,
      nonce: pkce.nonce,
      verifier: pkce.verifier,
      redirectURI,
      returnTo: safeReturnTo(returnTo),
    };
    this.storage?.setItem(PENDING_KEY, JSON.stringify(pending));
    const u = new URL(endpoint);
    u.searchParams.set('response_type', 'code');
    u.searchParams.set('client_id', cfg.clientID);
    u.searchParams.set('redirect_uri', redirectURI);
    u.searchParams.set('scope', cfg.scopes.join(' '));
    u.searchParams.set('state', pkce.state);
    u.searchParams.set('nonce', pkce.nonce);
    u.searchParams.set('code_challenge', pkce.challenge);
    u.searchParams.set('code_challenge_method', 'S256');
    if (loginHint) u.searchParams.set('login_hint', loginHint);
    this.navigate(u.toString());
  }

  async completeSignIn(search: URLSearchParams): Promise<string> {
    const raw = this.storage?.getItem(PENDING_KEY) ?? null;
    this.storage?.removeItem(PENDING_KEY);
    const providerError = search.get('error');
    if (providerError) {
      throw new ApiError(400, providerError, search.get('error_description') ?? '');
    }
    let pending: Pending | null = null;
    try {
      pending = raw ? (JSON.parse(raw) as Pending) : null;
    } catch {
      pending = null;
    }
    const code = search.get('code');
    if (!pending || !code || search.get('state') !== pending.state) {
      throw new ApiError(400, 'InvalidCallback', 'The sign-in response did not match a sign-in started in this tab.');
    }
    const body = await this.postJson('/api/auth/callback', {
      code,
      codeVerifier: pending.verifier,
      redirectURI: pending.redirectURI,
      nonce: pending.nonce,
    });
    this.tokens.set(tokensFrom(body));
    return safeReturnTo(pending.returnTo);
  }

  refresh(): Promise<boolean> {
    this.refreshing ??= this.doRefresh().finally(() => {
      this.refreshing = undefined;
    });
    return this.refreshing;
  }

  private async doRefresh(): Promise<boolean> {
    const current = this.tokens.get();
    if (!current?.refreshToken) {
      if (current) this.tokens.requireSignIn();
      return false;
    }
    try {
      const body = await this.postJson('/api/auth/refresh', { refreshToken: current.refreshToken });
      const next = tokensFrom(body);
      this.tokens.set({ ...next, refreshToken: next.refreshToken });
      return true;
    } catch (e) {
      if (e instanceof ApiError && (e.status === 0 || e.status >= 500)) {
        this.arm(30_000);
        return false;
      }
      this.tokens.requireSignIn();
      return false;
    }
  }

  private schedule(): void {
    const t = this.tokens.get();
    if (!t?.refreshToken) {
      this.disarm();
      return;
    }
    this.arm(Math.max(0, t.expiresAtMs - REFRESH_LEAD_MS - this.now()));
  }

  private arm(ms: number): void {
    this.disarm();
    this.timer = setTimeout(() => void this.refresh(), ms);
  }

  private disarm(): void {
    if (this.timer !== undefined) clearTimeout(this.timer);
    this.timer = undefined;
  }

  async signOut(): Promise<void> {
    const idToken = this.tokens.idToken();
    this.storage?.removeItem(PENDING_KEY);
    this.tokens.clear('signed-out');
    try {
      const out = await this.postJson<{ endSessionURL?: string }>('/api/auth/logout', {
        ...(idToken ? { idToken } : {}),
        postLogoutRedirectURI: `${this.origin()}/`,
      });
      const url = typeof out?.endSessionURL === 'string' ? httpUrl(out.endSessionURL) : null;
      if (url) this.navigate(url);
    } catch {
      // The viewer is signed out locally either way.
    }
  }

  async resume(): Promise<void> {
    const t = this.tokens.get();
    if (t && t.expiresAtMs <= this.now()) await this.refresh();
  }

  private async getJson<T>(path: string): Promise<T> {
    const res = await this.fetchFn(path, { headers: { Accept: 'application/json' }, cache: 'no-store', credentials: 'omit' });
    if (!res.ok) throw await errorFromResponse(res, 'GET', path);
    return (await res.json()) as T;
  }

  private async postJson<T = unknown>(path: string, body: unknown): Promise<T> {
    let res: Response;
    try {
      res = await this.fetchFn(path, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify(body),
        cache: 'no-store',
        credentials: 'omit',
      });
    } catch {
      throw new ApiError(0, 'NetworkError', 'the request could not be sent');
    }
    if (!res.ok) throw await errorFromResponse(res, 'POST', path);
    return (res.status === 204 ? undefined : await res.json()) as T;
  }
}
