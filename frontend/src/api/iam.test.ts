import { beforeEach, describe, expect, test, vi } from 'vitest';
import { api } from './client';
import {
  attachMemberPolicy, attachAccountPolicy, createAccount, createAccountKey, createPolicy, deleteAccount, deletePolicy,
  detachAccountPolicy, detachMemberPolicy, disableAccount, editPolicy, enableAccount, listAccountKeys, listAccountPolicies,
  listAccounts, listHolders, listMemberPolicies, listPolicies, revokeAccountKey,
} from './iam';

vi.mock('./client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const DOC = { version: 1, statements: [{ effect: 'allow' as const, actions: ['project:Get*'], resources: ['*'] }] };

describe('iam client', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    for (const mock of [api.get, api.post, api.put, api.delete]) vi.mocked(mock).mockResolvedValue({ data: {} } as never);
  });

  test('policies unwrap the list and write name and document', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { policies: [{ id: 'Owner' }] } } as never);
    expect(await listPolicies('o1')).toEqual([{ id: 'Owner' }]);
    expect(api.get).toHaveBeenCalledWith('/orgs/o1/iam/policies/');
    await createPolicy('o1', 'ops', DOC);
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/iam/policies/', { name: 'ops', document: DOC });
    await editPolicy('o1', 'pol 1', 'ops', DOC);
    expect(api.put).toHaveBeenCalledWith('/orgs/o1/iam/policies/pol%201', { name: 'ops', document: DOC });
    await deletePolicy('o1', 'pol-1');
    expect(api.delete).toHaveBeenCalledWith('/orgs/o1/iam/policies/pol-1');
  });

  test('holders and a member\'s attachments unwrap their lists', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { holders: [{ id: 'u1' }] } } as never);
    expect(await listHolders('o1', 'pol-1')).toEqual([{ id: 'u1' }]);
    expect(api.get).toHaveBeenCalledWith('/orgs/o1/iam/policies/pol-1/holders');
    vi.mocked(api.get).mockResolvedValueOnce({ data: { attachments: [{ policy: 'Viewer' }] } } as never);
    expect(await listMemberPolicies('o1', 'u1')).toEqual([{ policy: 'Viewer' }]);
    expect(api.get).toHaveBeenCalledWith('/orgs/o1/iam/members/u1/policies/');
  });

  test('a member with no attachment, answered 404, holds nothing', async () => {
    vi.mocked(api.get).mockRejectedValueOnce({ response: { status: 404, data: { error: 'not a member' } } });
    expect(await listMemberPolicies('o1', 'u1')).toEqual([]);
    vi.mocked(api.get).mockRejectedValueOnce({ response: { status: 500, data: { error: 'boom' } } });
    await expect(listMemberPolicies('o1', 'u1')).rejects.toBeTruthy();
  });

  test('attach sends the policy and scope, detach names the scope in the query', async () => {
    await attachMemberPolicy('o1', 'u1', { policy: 'Viewer', scope: '*' }, 'viewer');
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/iam/members/u1/policies/', { policy: 'Viewer', scope: '*', seenRole: 'viewer' });
    await detachMemberPolicy('o1', 'u1', { policy: 'Viewer', scope: 'prj-abc' }, 'custom');
    expect(api.delete).toHaveBeenCalledWith('/orgs/o1/iam/members/u1/policies/Viewer?scope=prj-abc&seenRole=custom');
  });

  test('service accounts, their state and keys', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { serviceAccounts: [{ id: 'sa1' }] } } as never);
    expect(await listAccounts('o1')).toEqual([{ id: 'sa1' }]);
    expect(api.get).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/');
    await createAccount('o1', 'ci');
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/', { name: 'ci' });
    await disableAccount('o1', 'sa1');
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1/disable');
    await enableAccount('o1', 'sa1');
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1/enable');
    await deleteAccount('o1', 'sa1');
    expect(api.delete).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1');
    vi.mocked(api.get).mockResolvedValueOnce({ data: { keys: [{ keyId: 'k1' }] } } as never);
    expect(await listAccountKeys('o1', 'sa1')).toEqual([{ keyId: 'k1' }]);
    expect(api.get).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1/keys/');
    await createAccountKey('o1', 'sa1', { name: 'deploy', expiresInDays: 30 });
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1/keys/', { name: 'deploy', expiresInDays: 30 });
    await revokeAccountKey('o1', 'sa1', 'k1');
    expect(api.delete).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1/keys/k1');
  });

  test('account policies', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { attachments: [{ policy: 'Viewer' }] } } as never);
    expect(await listAccountPolicies('o1', 'sa1')).toEqual([{ policy: 'Viewer' }]);
    expect(api.get).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1/policies/');
    await attachAccountPolicy('o1', 'sa1', { policy: 'Viewer', scope: '*' });
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1/policies/', { policy: 'Viewer', scope: '*' });
    await detachAccountPolicy('o1', 'sa1', { policy: 'Viewer', scope: '*' });
    expect(api.delete).toHaveBeenCalledWith('/orgs/o1/iam/service-accounts/sa1/policies/Viewer?scope=*');
  });
});
