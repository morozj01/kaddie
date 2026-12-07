import { describe, expect, it } from 'vitest';

import { TokenStore } from '../auth/tokens';
import { apiError, FakeBackend, json, kubeForbidden, kubeNotFound } from '../test/harness';
import { ApiClient } from './client';
import { ApiError, PermissionError } from './errors';

function client(b: FakeBackend) {
  const tokens = new TokenStore(null);
  tokens.set({ idToken: 'kube-token-123', expiresAtMs: Date.now() + 60_000 });
  return { api: new ApiClient(tokens, b.fetch), tokens };
}

describe('API client', () => {
  it('sends the kube token as a bearer token and nothing else of the viewer', async () => {
    const b = new FakeBackend().on('GET', '/api/whoami', { username: 'alice' });
    await client(b).api.get('/api/whoami');
    expect(b.calls[0]?.headers.authorization).toBe('Bearer kube-token-123');
  });

  it('turns the error envelope into an ApiError with status, code and message', async () => {
    const b = new FakeBackend().on('GET', '/api/sessions/x', apiError(403, 'VisibilityDenied', 'need get pods/log in prod'));
    const err = await client(b).api.get('/api/sessions/x').catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).not.toBeInstanceOf(PermissionError);
    expect(err).toMatchObject({ status: 403, code: 'VisibilityDenied', message: 'need get pods/log in prod' });
  });

  it('a 401 sends the viewer back to sign-in and clears the token', async () => {
    const b = new FakeBackend().on('GET', '/api/whoami', apiError(401, 'Unauthenticated', 'expired'));
    const { api, tokens } = client(b);
    await expect(api.get('/api/whoami')).rejects.toMatchObject({ status: 401, code: 'Unauthenticated' });
    expect(tokens.get()).toBeNull();
    expect(tokens.signedOutReason()).toBe('expired');
  });

  it('UT26 a 403 from /api/k8s becomes PermissionError with verb, resource and namespace', async () => {
    const b = new FakeBackend().on('GET', /^\/api\/k8s\//, kubeForbidden('get', 'sreproposals', 'kaddie.org', 'kaddie-system'));
    const err = await client(b).api.get('/api/k8s/apis/kaddie.org/v1alpha1/namespaces/kaddie-system/sreproposals/p1').catch((e: unknown) => e);
    expect(err).toBeInstanceOf(PermissionError);
    expect(err).toMatchObject({ verb: 'get', resource: 'sreproposals.kaddie.org', namespace: 'kaddie-system' });
  });

  it('a cluster-scoped 403 has an empty namespace, and a non-Forbidden Status stays an ApiError', async () => {
    const b = new FakeBackend()
      .on('GET', '/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs/default', kubeForbidden('get', 'sreconfigs', 'kaddie.org'))
      .on('GET', '/api/k8s/x', kubeNotFound('thing'));
    const { api } = client(b);
    await expect(api.get('/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs/default')).rejects.toMatchObject({ verb: 'get', resource: 'sreconfigs.kaddie.org', namespace: '' });
    const nf = await api.get('/api/k8s/x').catch((e: unknown) => e);
    expect(nf).toMatchObject({ status: 404, code: 'NotFound' });
    expect(nf).not.toBeInstanceOf(PermissionError);
  });

  it('a proxy refusal (NotAllowed envelope) is an ApiError, not a missing permission', async () => {
    const b = new FakeBackend().on('GET', /^\/api\/k8s\//, apiError(403, 'NotAllowed', 'not on the allowlist'));
    const err = await client(b).api.get('/api/k8s/api/v1/secrets').catch((e: unknown) => e);
    expect(err).not.toBeInstanceOf(PermissionError);
    expect(err).toMatchObject({ status: 403, code: 'NotAllowed' });
  });

  it('passes JSON bodies and queries, and reports an unreachable server', async () => {
    const b = new FakeBackend().on('POST', '/api/sessions', (c) => json({ got: c.body }));
    const { api } = client(b);
    expect(await api.post('/api/sessions', { message: 'hi' })).toEqual({ got: { message: 'hi' } });
    await api.get('/api/sessions', { query: { source: 'Human', empty: '' } }).catch(() => undefined);
    expect(b.calls[1]?.search.get('source')).toBe('Human');
    expect(b.calls[1]?.search.has('empty')).toBe(false);
    const down = new ApiClient(client(b).tokens, () => Promise.reject(new TypeError('Failed to fetch')));
    await expect(down.get('/api/whoami')).rejects.toMatchObject({ code: 'NetworkError' });
  });
});
