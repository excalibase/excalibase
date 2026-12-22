import { describe, test, expect, beforeEach, vi } from 'vitest';
import { api } from './client';
import {
  adminDeleteUser, cancelAccountDeletion, confirmAccountDeletion, deleteAccountNow, deleteAccountNowByLink, getDeletionPreview, refusedOrgs, requestAccountDeletion,
  tokenFromFragment, transferOrgOwnership,
} from './accountDelete';

vi.mock('./client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const PASSWORD = ['Acct', '9', 'pass'].join('');

describe('account deletion api', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the preview is read from the signed-in account', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: { canDelete: true } } as never);
    expect(await getDeletionPreview()).toEqual({ canDelete: true });
    expect(api.get).toHaveBeenCalledWith('/auth/account/deletion-preview');
  });

  test('a request sends only the proof given, and answers pending or confirm-by-email', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'pending', dueAt: '2026-12-19T00:00:00Z' } } as never);
    expect(await requestAccountDeletion({ password: PASSWORD, code: '123456', confirm: 'dev@test.com' }))
      .toEqual({ status: 'pending', dueAt: '2026-12-19T00:00:00Z' });
    expect(api.post).toHaveBeenLastCalledWith('/auth/account/delete', { password: PASSWORD, code: '123456', confirm: 'dev@test.com' });

    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'confirm_by_email' } } as never);
    expect(await requestAccountDeletion({ password: '', recoveryCode: 'AAAAA-BBBBB', confirm: 'dev@test.com' }))
      .toEqual({ status: 'confirm_by_email' });
    expect(api.post).toHaveBeenLastCalledWith('/auth/account/delete', { recoveryCode: 'AAAAA-BBBBB', confirm: 'dev@test.com' });
  });

  test('delete now at the start sends the choice and the typed words, and answers deleting', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'deleting', dueAt: '2026-12-19T00:00:00Z' } } as never);
    expect(await requestAccountDeletion({ password: PASSWORD, confirm: 'dev@test.com', confirmNow: 'delete now' }))
      .toEqual({ status: 'deleting', dueAt: '2026-12-19T00:00:00Z' });
    expect(api.post).toHaveBeenLastCalledWith('/auth/account/delete', { password: PASSWORD, confirm: 'dev@test.com', deleteNow: true, confirmNow: 'delete now' });
  });

  test('delete now during the 7 days posts the cancel token with the proof, or the second link alone', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'deleting' } } as never);
    expect(await deleteAccountNow({ token: 'tok-c', confirmNow: 'delete now', password: PASSWORD, code: '' }))
      .toEqual({ status: 'deleting' });
    expect(api.post).toHaveBeenLastCalledWith('/auth/account/delete/now', { token: 'tok-c', confirmNow: 'delete now', password: PASSWORD });
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'deleting' } } as never);
    await deleteAccountNowByLink('tok-link');
    expect(api.post).toHaveBeenLastCalledWith('/auth/account/delete/now', { confirmToken: 'tok-link' });
  });

  test('confirm and cancel post the mailed token', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'pending', dueAt: '2026-12-19T00:00:00Z' } } as never);
    expect(await confirmAccountDeletion('tok-1')).toEqual({ status: 'pending', dueAt: '2026-12-19T00:00:00Z' });
    expect(api.post).toHaveBeenLastCalledWith('/auth/account/delete/confirm', { token: 'tok-1' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'restored' } } as never);
    await cancelAccountDeletion('tok-2');
    expect(api.post).toHaveBeenLastCalledWith('/auth/account/delete/cancel', { token: 'tok-2' });
  });

  test('a transfer names the new owner and the proof, with the org id escaped', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'transferred' } } as never);
    await transferOrgOwnership('o 1', { userId: 'u2', password: PASSWORD, code: '' });
    expect(api.post).toHaveBeenCalledWith('/orgs/o%201/transfer-ownership', { userId: 'u2', password: PASSWORD });
  });

  test('an admin delete tells a finished delete from a pending one', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 200, data: { status: 'deleted' } } as never);
    expect(await adminDeleteUser('u 1')).toEqual({ status: 'deleted' });
    expect(api.delete).toHaveBeenCalledWith('/auth/users/u%201');
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { status: 'pending', detail: 'projects first' } } as never);
    expect(await adminDeleteUser('u2')).toEqual({ status: 'pending', detail: 'projects first' });
  });

  test('the orgs of a refusal are read from its body, and nothing else is taken for them', () => {
    const orgs = [{ id: 'o1', name: 'Acme', otherMembers: 2 }];
    expect(refusedOrgs({ response: { status: 409, data: { error: 'x', orgs } } })).toEqual(orgs);
    expect(refusedOrgs({ response: { status: 409, data: { error: 'x', projects: [] } } })).toEqual([]);
    expect(refusedOrgs({ response: { status: 500, data: { orgs } } })).toEqual([]);
    expect(refusedOrgs(new Error('down'))).toEqual([]);
  });

  test('the token is read from the fragment, never the query', () => {
    expect(tokenFromFragment('#token=abc%2Bdef')).toBe('abc+def');
    expect(tokenFromFragment('')).toBe('');
    expect(tokenFromFragment('#other=1')).toBe('');
  });
});
