import { useMemberOrgs, useMyProjects } from '../../hooks/useMemberOrgs';
import { useTiers } from '../../api/tiers';
import { useUsageOptions } from '../../pages/usage/useOrgUsage';
import { orgUsage } from '../../pages/usage/usageModel';
import { useProjectContainers } from '../../api/projectContainers';

export interface ProjectRoom {
  // True only when the plan's limit is known and reached; anything unread claims nothing.
  readonly full: boolean;
  readonly limit?: number;
}

// Whether the plan of this project's organisation has room for one more project.
export function useProjectRoom(projectId: string): ProjectRoom {
  const { data: projects } = useMyProjects();
  const { orgs } = useMemberOrgs();
  const tiers = useTiers();
  const options = useUsageOptions();
  const { containers, loaded } = useProjectContainers();
  const orgId = projects.find((p) => p.projectId === projectId)?.orgId;
  const tierName = orgs.find((o) => o.id === orgId)?.tier;
  const tier = tiers.data?.find((t) => t.tier === tierName);
  if (!tier) return { full: false };
  const ofOrg = loaded ? containers.filter((c) => c.orgId === orgId) : undefined;
  const { used, limit } = orgUsage(projects.filter((p) => p.orgId === orgId), tier, new Map(), { ...options, containers: ofOrg }).projects;
  return used !== null && limit !== null && used >= limit ? { full: true, limit } : { full: false };
}
