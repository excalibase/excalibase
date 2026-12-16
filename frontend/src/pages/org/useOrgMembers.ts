import { useQuery } from '@tanstack/react-query';
import { listOrgMembers, listPendingInvites, type PendingInvite } from '../../api/orgs';

export const membersKey = (orgId: string) => ['org-members', orgId] as const;
export const invitesKey = (orgId: string) => ['org-invites', orgId] as const;

export const useOrgMembers = (orgId: string) => useQuery({ queryKey: membersKey(orgId), queryFn: () => listOrgMembers(orgId) });

// The pending list is a courtesy next to the members: when it cannot be read the page shows none rather than failing.
export const useOrgInvites = (orgId: string) =>
  useQuery({ queryKey: invitesKey(orgId), queryFn: () => listPendingInvites(orgId).catch(() => [] as PendingInvite[]) });
