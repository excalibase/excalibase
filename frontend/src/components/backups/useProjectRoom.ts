import { useMemberOrgs, useMyProjects } from '../../hooks/useMemberOrgs';
import { useTiers } from '../../api/tiers';
import { useUsageOptions } from '../../pages/usage/useOrgUsage';
import { orgUsage } from '../../pages/usage/usageModel';

export interface ProjectRoom {
  // True only when the plan's limit is known and reached; anything unread claims nothing.
  readonly full: boolean;
  readonly used?: number;
  readonly limit?: number;
}

// Whether the plan of this project's organisation has room for one more project.
export function useProjectRoom(projectId: string): ProjectRoom {
  const { data: projects } = useMyProjects();
  const { orgs } = useMemberOrgs();
  const tiers = useTiers();
  const options = useUsageOptions();
  const orgId = projects.find((p) => p.projectId === projectId)?.orgId;
  const tierName = orgs.find((o) => o.id === orgId)?.tier;
  const tier = tiers.data?.find((t) => t.tier === tierName);
  if (!tier) return { full: false };
  const { used, limit } = orgUsage(projects.filter((p) => p.orgId === orgId), tier, new Map(), options).projects;
  return limit !== null && used >= limit ? { full: true, used, limit } : { full: false };
}
