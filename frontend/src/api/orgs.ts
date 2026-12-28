import { api } from './client';

export interface Org {
  id: string;
  name: string;
  slug: string;
  tier: string;
  ownerId: string;
  // The caller's membership role in this org (e.g. "owner"), included by the
  // orgs-for-user listing. Optional: absent on admin/cross-org responses.
  role?: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface OrgMember {
  orgId: string;
  userId: string;
  role: string;
  email: string;
  username: string;
  createdAt?: string;
}

export interface ProjectMember {
  projectId: string;
  orgId: string;
  userId: string;
  role: string;
  email: string;
  username: string;
  createdAt?: string;
}

export async function listMyOrgs(): Promise<Org[]> {
  const { data } = await api.get<Org[]>('/orgs');
  return data;
}

export async function acceptInvite(token: string): Promise<void> {
  await api.post('/orgs/invites/accept', { token });
}

export async function getOrg(orgId: string): Promise<Org> {
  const { data } = await api.get<Org>(`/orgs/${orgId}`);
  return data;
}

export async function createOrg(name: string, slug: string): Promise<Org> {
  const { data } = await api.post<Org>('/orgs', { name, slug });
  return data;
}

export async function updateOrg(orgId: string, updates: { name?: string; tier?: string }): Promise<Org> {
  const { data } = await api.patch<Org>(`/orgs/${orgId}`, updates);
  return data;
}

export async function deleteOrg(orgId: string): Promise<void> {
  await api.delete(`/orgs/${orgId}`);
}

// What the caller may do in an org, answered by the server's own checks (roles
// or IAM policies). It only decides which buttons to show; every route still refuses on its own.
export type OrgAction =
  | 'org:Update'
  | 'org:Delete'
  | 'iam:InviteMember'
  | 'iam:UpdateMember'
  | 'iam:RemoveMember'
  | 'iam:ManageProjectMembers'
  | 'iam:WritePolicy'
  | 'project:Create'
  | 'project:Delete'
  | 'project:SetDeletionProtection';

export async function getMyAccess(orgId: string): Promise<Partial<Record<OrgAction, boolean>>> {
  const { data } = await api.get<{ actions: Partial<Record<OrgAction, boolean>> }>(`/orgs/${orgId}/my-access`);
  return data.actions;
}

export async function listOrgMembers(orgId: string, signal?: AbortSignal): Promise<OrgMember[]> {
  const url = `/orgs/${orgId}/members`;
  const { data } = await (signal ? api.get<OrgMember[]>(url, { signal }) : api.get<OrgMember[]>(url));
  return data;
}

// The server files a pending invite whether or not the address has an account (it never looks one up): the answer
// carries a one-time link that only the inviter sees, and the person joins by accepting it.
export interface InviteResult {
  status: 'invited' | 'pending';
  inviteLink?: string;
  expiresAt?: string;
  // The server mailed the invite to the address.
  emailed?: boolean;
}

export async function inviteOrgMember(orgId: string, email: string, role: string): Promise<InviteResult> {
  const { data } = await api.post<InviteResult>(`/orgs/${orgId}/members`, { email, role });
  return data;
}

// seenRole is the role the page showed: the server refuses the change when the person holds another one by now.
export async function updateOrgMemberRole(orgId: string, userId: string, role: string, seenRole: string): Promise<void> {
  await api.patch(`/orgs/${orgId}/members/${userId}`, { role, seenRole });
}

// Leaving names no seen role: whoever leaves wants to, whatever their role is by now.
export async function removeOrgMember(orgId: string, userId: string, seenRole?: string): Promise<void> {
  const url = `/orgs/${orgId}/members/${userId}`;
  await (seenRole ? api.delete(url, { params: { seenRole } }) : api.delete(url));
}

export async function cancelOrgInvite(orgId: string, inviteId: number): Promise<void> {
  await api.delete(`/orgs/${orgId}/invites/${inviteId}`);
}

export async function listProjectMembers(orgId: string, projectId: string): Promise<ProjectMember[]> {
  const { data } = await api.get<ProjectMember[]>(`/orgs/${orgId}/projects/${projectId}/members`);
  return data;
}

export async function addProjectMember(orgId: string, projectId: string, userId: string, role: string): Promise<void> {
  await api.post(`/orgs/${orgId}/projects/${projectId}/members`, { userId, role });
}

export interface PendingInvite {
  id: number;
  orgId: string;
  email: string;
  role: string;
  invitedBy: string;
  expiresAt?: string;
  createdAt?: string;
}

export async function listPendingInvites(orgId: string): Promise<PendingInvite[]> {
  const { data } = await api.get<PendingInvite[]>(`/orgs/${orgId}/invites`);
  return data;
}
