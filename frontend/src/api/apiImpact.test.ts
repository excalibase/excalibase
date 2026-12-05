import { describe, test, expect, vi, beforeEach } from 'vitest';
import { api } from './client';
import { fetchApiImpact, impactOf } from './apiImpact';

vi.mock('./client', () => ({ api: { post: vi.fn() } }));

beforeEach(() => vi.clearAllMocks());

describe('fetchApiImpact', () => {
  test('posts the planned changes to the project api-impact route', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { breaking: true, checked: true, advice: [] } } as never);
    const out = await fetchApiImpact('p1', [{ op: 'drop_column', table: 'orders', column: 'note' }]);
    expect(api.post).toHaveBeenCalledWith('/schema/p1/api-impact', { changes: [{ op: 'drop_column', table: 'orders', column: 'note' }] });
    expect(out.breaking).toBe(true);
  });

  test('a failed call rejects so the caller says it could not check', async () => {
    vi.mocked(api.post).mockRejectedValueOnce(new Error('boom'));
    await expect(fetchApiImpact('p1', [{ op: 'drop_table', table: 't' }])).rejects.toThrow('boom');
  });
});

describe('impactOf', () => {
  test('an answer is checked only when the server says so', () => {
    expect(impactOf({ checked: true, breaking: false, advice: [] })).toEqual({ status: 'safe', advice: [] });
    expect(impactOf({ checked: true, breaking: true, advice: [] }).status).toBe('breaking');
    expect(impactOf({ checked: false, breaking: false, advice: [] }).status).toBe('unchecked');
  });

  test('an answer that does not say it was checked is not a safe answer', () => {
    expect(impactOf({} as never).status).toBe('unchecked');
    expect(impactOf(undefined).status).toBe('unchecked');
  });

  test('a notes-only advice list does not make a change breaking', () => {
    const note = { code: 'api_unchecked', severity: 'note' as const, message: 'x', statement: 1 };
    expect(impactOf({ checked: true, breaking: false, advice: [note] }).status).toBe('safe');
  });
});
