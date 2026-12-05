import { beforeEach, describe, expect, test, vi } from 'vitest';
import { api } from './client';
import { EMERGENCY_WORD, getSigningKeyStatus, runSigningKeyOp, signingKeyProblem } from './signingKey';

vi.mock('./client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

describe('the signing key api', () => {
  beforeEach(() => vi.clearAllMocks());

  test('reads the status', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: { current: { kid: 'k1', at: '2026-12-01T00:00:00Z' } } } as never);
    expect((await getSigningKeyStatus()).current.kid).toBe('k1');
    expect(api.get).toHaveBeenCalledWith('/admin/signing-key/status');
  });

  test('a rotation step posts to its own route with no body', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { current: { kid: 'k1', at: '2026-12-01T00:00:00Z' } } } as never);
    await runSigningKeyOp('promote');
    expect(api.post).toHaveBeenCalledWith('/admin/signing-key/promote', undefined);
  });

  test('an emergency carries the server word, and nothing else does', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { current: { kid: 'k2', at: '2026-12-06T00:00:00Z' } } } as never);
    await runSigningKeyOp('emergency');
    expect(api.post).toHaveBeenCalledWith('/admin/signing-key/emergency', { confirm: EMERGENCY_WORD });
    expect(EMERGENCY_WORD).toBe('expire-access-tokens');
  });

  test('a refusal shows the server text, anything else a fixed sentence', () => {
    const refusal = { response: { status: 409, data: { error: 'the staged key has not been published long enough' } } };
    expect(signingKeyProblem(refusal)).toBe('the staged key has not been published long enough');
    const failure = { response: { status: 500, data: { error: 'pq: connection refused at 10.0.0.1' } } };
    expect(signingKeyProblem(failure)).toBe('The request failed. Nothing is known to have changed; check the server log.');
    expect(signingKeyProblem(new Error('Network Error at 10.0.0.1'))).toBe('The request failed. Nothing is known to have changed; check the server log.');
  });

  test('the half-done rotation message reaches the operator, so they can repair it', () => {
    const half = { response: { status: 500, data: { error: 'the ring is written but the legacy key leaves are not updated; run mirror-legacy to repair' } } };
    expect(signingKeyProblem(half)).toContain('mirror-legacy');
  });
});
