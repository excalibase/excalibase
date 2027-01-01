import { api } from './client';

// The built-in policy that hands over owner rights; only an Owner may attach it, or change who holds it.
export const OWNER_POLICY = 'OwnerAccess';

export interface PolicyStatement {
  effect: 'allow' | 'deny';
  actions: string[];
  resources: string[];
}

export interface PolicyDocument {
  version: number;
  statements: PolicyStatement[];
}

// A built-in policy has its name as its id and cannot be changed; an org's own has a generated id.
export interface Policy {
  id: string;
  name: string;
  managed: boolean;
  version: number;
  denyBearing: boolean;
  document: PolicyDocument;
  createdBy?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface PolicyHolder {
  kind: string;
  id: string;
  name: string;
  email?: string;
  scope: string;
}

// What a member or an account holds: a policy at a scope ("*" or one project by its prj- id).
export interface Attachment {
  policy: string;
  managed: boolean;
  scope: string;
  version?: number;
  denyBearing: boolean;
}

export interface AttachmentChange {
  policy: string;
  scope: string;
}

export interface ServiceAccount {
  id: string;
  orgId: string;
  name: string;
  disabledAt?: string;
  createdBy?: string;
  createdAt: string;
}

export interface ServiceAccountKey {
  keyId: string;
  serviceAccountId: string;
  name?: string;
  status: string;
  expiresAt: string;
  createdAt: string;
  lastUsed?: string;
  revokedAt?: string;
}

// The one answer that carries a secret; it is never listed again.
export interface CreatedServiceAccountKey extends ServiceAccountKey {
  secret: string;
}

const base = (orgId: string) => `/orgs/${orgId}/iam`;
const policyPath = (orgId: string, policyId: string) => `${base(orgId)}/policies/${encodeURIComponent(policyId)}`;
const accountPath = (orgId: string, accountId: string) => `${base(orgId)}/service-accounts/${encodeURIComponent(accountId)}`;
const memberPath = (orgId: string, userId: string) => `${base(orgId)}/members/${encodeURIComponent(userId)}`;
const heldPath = (root: string, change: AttachmentChange) => `${root}/policies/${encodeURIComponent(change.policy)}?scope=${encodeURIComponent(change.scope)}`;

// The actions a policy may name, as the server's catalogue has them.
export async function listActions(orgId: string): Promise<string[]> {
  const { data } = await api.get<{ actions: string[] }>(`${base(orgId)}/actions`);
  return data.actions;
}

export async function listPolicies(orgId: string): Promise<Policy[]> {
  const { data } = await api.get<{ policies: Policy[] }>(`${base(orgId)}/policies/`);
  return data.policies;
}

export async function createPolicy(orgId: string, name: string, document: PolicyDocument): Promise<Policy> {
  const { data } = await api.post<Policy>(`${base(orgId)}/policies/`, { name, document });
  return data;
}

export async function editPolicy(orgId: string, policyId: string, name: string, document: PolicyDocument): Promise<Policy> {
  const { data } = await api.put<Policy>(policyPath(orgId, policyId), { name, document });
  return data;
}

export async function deletePolicy(orgId: string, policyId: string): Promise<void> {
  await api.delete(policyPath(orgId, policyId));
}

export async function listHolders(orgId: string, policyId: string): Promise<PolicyHolder[]> {
  const { data } = await api.get<{ holders: PolicyHolder[] }>(`${policyPath(orgId, policyId)}/holders`);
  return data.holders;
}

// The server answers 404 for a person who holds nothing, so that is an empty list here.
export async function listMemberPolicies(orgId: string, userId: string): Promise<Attachment[]> {
  try {
    const { data } = await api.get<{ attachments: Attachment[] }>(`${memberPath(orgId, userId)}/policies/`);
    return data.attachments;
  } catch (err) {
    if ((err as { response?: { status?: number } }).response?.status === 404) return [];
    throw err;
  }
}

// seenRole is the member's role as the list showed it: the server refuses the change when it is another by now.
export async function attachMemberPolicy(orgId: string, userId: string, change: AttachmentChange, seenRole: string): Promise<void> {
  await api.post(`${memberPath(orgId, userId)}/policies/`, { ...change, seenRole });
}

export async function detachMemberPolicy(orgId: string, userId: string, change: AttachmentChange, seenRole: string): Promise<void> {
  await api.delete(`${heldPath(memberPath(orgId, userId), change)}&seenRole=${encodeURIComponent(seenRole)}`);
}

export async function listAccounts(orgId: string): Promise<ServiceAccount[]> {
  const { data } = await api.get<{ serviceAccounts: ServiceAccount[] }>(`${base(orgId)}/service-accounts/`);
  return data.serviceAccounts;
}

export async function createAccount(orgId: string, name: string): Promise<ServiceAccount> {
  const { data } = await api.post<ServiceAccount>(`${base(orgId)}/service-accounts/`, { name });
  return data;
}

export async function disableAccount(orgId: string, accountId: string): Promise<void> {
  await api.post(`${accountPath(orgId, accountId)}/disable`);
}

export async function enableAccount(orgId: string, accountId: string): Promise<void> {
  await api.post(`${accountPath(orgId, accountId)}/enable`);
}

export async function deleteAccount(orgId: string, accountId: string): Promise<void> {
  await api.delete(accountPath(orgId, accountId));
}

export async function listAccountKeys(orgId: string, accountId: string): Promise<ServiceAccountKey[]> {
  const { data } = await api.get<{ keys: ServiceAccountKey[] }>(`${accountPath(orgId, accountId)}/keys/`);
  return data.keys;
}

export async function createAccountKey(
  orgId: string, accountId: string, body: { name?: string; expiresInDays?: number },
): Promise<CreatedServiceAccountKey> {
  const { data } = await api.post<CreatedServiceAccountKey>(`${accountPath(orgId, accountId)}/keys/`, body);
  return data;
}

export async function revokeAccountKey(orgId: string, accountId: string, keyId: string): Promise<void> {
  await api.delete(`${accountPath(orgId, accountId)}/keys/${encodeURIComponent(keyId)}`);
}

export async function listAccountPolicies(orgId: string, accountId: string): Promise<Attachment[]> {
  const { data } = await api.get<{ attachments: Attachment[] }>(`${accountPath(orgId, accountId)}/policies/`);
  return data.attachments;
}

export async function attachAccountPolicy(orgId: string, accountId: string, change: AttachmentChange): Promise<void> {
  await api.post(`${accountPath(orgId, accountId)}/policies/`, change);
}

export async function detachAccountPolicy(orgId: string, accountId: string, change: AttachmentChange): Promise<void> {
  await api.delete(heldPath(accountPath(orgId, accountId), change));
}
