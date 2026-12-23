import { api } from './client';

// A Studio account's own deletion and the org ownership transfer that unblocks it (EXC-989).

export interface DeletionOrg {
  id: string;
  name: string;
  otherMembers: number;
}

export interface DeletionProject {
  id: string;
  name: string;
  orgId: string;
  status: string;
  deletionProtection: boolean;
}

export interface DeletionKey {
  kind: string;
  id: string;
  name: string;
  projectId?: string;
  orgId?: string;
}

export interface DeletionPreview {
  soloOrgs: DeletionOrg[];
  sharedOrgs: DeletionOrg[];
  projects: DeletionProject[];
  protectedProjects: DeletionProject[];
  unscheduledProjects: DeletionProject[];
  teamKeys: DeletionKey[];
  keys: DeletionKey[];
  suspended: boolean;
  lastAdmin: boolean;
  pendingDueAt?: string;
  canDelete: boolean;
  graceDays: number;
}

// The password again, and a code or a recovery code when two-step is on. Empty fields are not sent.
export interface FreshProof {
  password: string;
  code?: string;
  recoveryCode?: string;
}

// 'deleting' is a deletion with no wait: the account is going now and there is no date (EXC-1111c).
export type DeletionRequested = { status: 'pending'; dueAt: string } | { status: 'deleting'; dueAt: string } | { status: 'confirm_by_email' };

// Delete now during the 7 days, from the mailed cancel page: the cancel token and the proof, or the second mailed link's token.
export type DeleteNowAnswer = { status: 'deleting' } | { status: 'confirm_by_email' };
export const DELETE_NOW_WORDS = 'delete now';

export type AdminDeleteResult = { status: 'deleted' } | { status: 'pending'; detail?: string };

const filled = (body: Record<string, string | undefined>) =>
  Object.fromEntries(Object.entries(body).filter(([, value]) => value !== undefined && value !== ''));

export const getDeletionPreview = async (): Promise<DeletionPreview> =>
  (await api.get<DeletionPreview>('/auth/account/deletion-preview')).data;

// With deleteNow the typed words go too; without it the body is what it always was.
export const requestAccountDeletion = async (proof: FreshProof & { confirm: string; confirmNow?: string }): Promise<DeletionRequested> => {
  const { confirmNow, ...rest } = proof;
  const body = confirmNow === undefined ? filled({ ...rest }) : { ...filled({ ...rest }), deleteNow: true, confirmNow };
  return (await api.post<DeletionRequested>('/auth/account/delete', body)).data;
};

export const deleteAccountNow = async (body: FreshProof & { token: string; confirmNow: string }): Promise<DeleteNowAnswer> =>
  (await api.post<DeleteNowAnswer>('/auth/account/delete/now', filled({ ...body }))).data;

// Asks, before the button, whether this account can still be mailed. It deletes nothing.
export const checkDeleteNow = async (token: string): Promise<{ noMail: boolean }> =>
  (await api.post<{ noMail: boolean }>('/auth/account/delete/now', { token, check: true })).data;

export const deleteAccountNowByLink = async (confirmToken: string): Promise<DeleteNowAnswer> =>
  (await api.post<DeleteNowAnswer>('/auth/account/delete/now', { confirmToken })).data;

export const confirmAccountDeletion = async (token: string): Promise<DeletionRequested> =>
  (await api.post<DeletionRequested>('/auth/account/delete/confirm', { token })).data;

export const cancelAccountDeletion = async (token: string): Promise<void> => {
  await api.post('/auth/account/delete/cancel', { token });
};

export const transferOrgOwnership = async (orgId: string, body: FreshProof & { userId: string }): Promise<void> => {
  await api.post(`/orgs/${encodeURIComponent(orgId)}/transfer-ownership`, filled({ ...body }));
};

// The admin's delete: 200 when the account is gone, 202 while the projects of the orgs it owned alone go first.
export const adminDeleteUser = async (userId: string): Promise<AdminDeleteResult> =>
  (await api.delete<AdminDeleteResult>(`/auth/users/${encodeURIComponent(userId)}`)).data;

// The orgs a 409 names: the shared orgs whose ownership must move first.
export function refusedOrgs(err: unknown): DeletionOrg[] {
  const response = (err as { response?: { status?: number; data?: { orgs?: unknown } } } | null)?.response;
  if (response?.status !== 409 || !Array.isArray(response.data?.orgs)) return [];
  return response.data.orgs as DeletionOrg[];
}

// Mailed links carry their token in the fragment, which browsers send to no server.
export function tokenFromFragment(hash: string): string {
  return new URLSearchParams(hash.replace(/^#/, '')).get('token') ?? '';
}
