import { describe, expect, it } from 'vitest';

import { challengeFor, newPkce, randomToken } from './pkce';

describe('PKCE', () => {
  it('UT4 derives S256 challenges per RFC 7636 appendix B', async () => {
    expect(await challengeFor('dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk')).toBe('E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM');
  });

  it('UT4 makes URL-safe verifiers, state and nonce that differ every time', async () => {
    const a = await newPkce();
    const b = await newPkce();
    for (const v of [a.verifier, a.challenge, a.state, a.nonce]) expect(v).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(a.verifier.length).toBeGreaterThanOrEqual(43);
    expect(a.verifier).not.toBe(b.verifier);
    expect(randomToken(16)).not.toBe(randomToken(16));
  });
});
