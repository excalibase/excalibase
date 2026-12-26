import { useQuery } from '@tanstack/react-query';
import { getMyAccess, type OrgAction } from '../api/orgs';

export interface OrgAccess {
  // True only when the server said so; while loading, on failure and for an unknown org it is false.
  can: (action: OrgAction) => boolean;
  isLoading: boolean;
  // True once the server has answered: only then does a false `can` mean "not allowed".
  isRead: boolean;
}

// Hides the buttons the signed-in person cannot use in an org. The answer is
// the server's own, so roles and IAM policies both count; the server still
// refuses what it refuses, this only keeps a dead button off the screen.
export function useOrgAccess(orgId: string | undefined): OrgAccess {
  const { data, isLoading } = useQuery({
    queryKey: ['org-access', orgId],
    queryFn: () => getMyAccess(orgId ?? ''),
    enabled: !!orgId,
    staleTime: 30_000,
  });
  return { can: (action) => data?.[action] === true, isLoading, isRead: data !== undefined };
}
