import { useQuery } from '@tanstack/react-query';
import { listOrgMembers } from '../../../../api/orgs';
import { useInstance } from '../../../../hooks/useProvisioning';
import { useMemberOrgs } from '../../../../hooks/useMemberOrgs';
import { membersKey } from '../../../../pages/org/useOrgMembers';
import { useAuthStore } from '../../../../stores/auth-store';
import type { NameOf } from './deployRows';

// Names for the account ids in a project's history. They come from the organization's member list, which the server
// shows to its members only, so nobody learns a name they could not already read. Someone else is not asked about.
export function useAccountNames(projectId: string): NameOf {
  const user = useAuthStore((s) => s.user);
  const orgId = useInstance(projectId).data?.orgId ?? '';
  const { orgs } = useMemberOrgs();
  const member = orgs.some((org) => org.id === orgId);
  const members = useQuery({ queryKey: membersKey(orgId), queryFn: () => listOrgMembers(orgId), enabled: member });
  return (userId) => {
    if (userId === user?.id) return user.username;
    return members.data?.find((m) => m.userId === userId)?.username;
  };
}
