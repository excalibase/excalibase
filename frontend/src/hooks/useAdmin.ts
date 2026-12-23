import { keepPreviousData, useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { PROJECT_FOLLOW_MS, RESPOND_ASYNC } from './projectFollow';

// AdminProject is the cross-org row returned by /api/admin/projects.
// cpuCores/memBytes are absent when Prometheus isn't wired in the backend.
export interface AdminProject {
  projectId: string;
  projectName: string;
  orgId: string;
  namespace: string;
  status: string;
  tier: string;
  dbType: string;
  createdAt: string | { time: string };
  deletionProtection: boolean;
  // Absent, not zero, when no reading could be taken.
  cpuCores?: number;
  memBytes?: number;
  // Who the project belongs to; a suspended owner reads "Suspended" (EXC-757).
  orgName?: string;
  ownerId?: string;
  ownerEmail?: string;
  ownerStatus?: string;
  ownerSuspended?: boolean;
  databaseState?: 'DOWN' | 'UNKNOWN';
  // Present while a delete has stopped: the step it stopped at and why.
  deletionStep?: string;
  deletionError?: string;
}

// ClusterCapacity mirrors the JSON shape from /api/capacity. The "tiers"
// map is keyed by lowercase tier name.
export interface ClusterCapacity {
  allocatableCpuMilli: number;
  allocatableMemBytes: number;
  usableCpuMilli: number;
  usableMemBytes: number;
  headroomPercent: number;
  requestedCpuMilli: number;
  requestedMemBytes: number;
  freeCpuMilli: number;
  freeMemBytes: number;
  projects: { total: number; byTier: Record<string, number> };
  tiers: Record<
    string,
    { projectsCanFit: number; perProjectCpuMilli: number; perProjectMemBytes: number; limitedBy: 'cpu' | 'memory'; currentlyProvisioned: number }
  >;
}

// StorageBudget mirrors /api/admin/storage: volume reservations against the
// share of the node's storage they may take. enabled=false is an unmetered install.
export interface StorageBudget {
  enabled: boolean;
  capacityBytes: number;
  percent: number;
  budgetBytes: number;
  allocatedBytes: number;
  tenantBytes: number;
  platformBytes: number;
  pendingBytes: number;
  freeBytes: number;
  usedPercent: number;
}

export const useStorageBudget = () =>
  useQuery({
    queryKey: ['admin', 'storage'],
    queryFn: async () => (await api.get<StorageBudget>('/admin/storage')).data,
    staleTime: 30_000,
    // The server gives up after its own timeout; retrying would keep the card
    // spinning for as long again before it said why.
    retry: false,
  });

// A page of the cross-org project list. Sort and filter words are the server's
// own; the server refuses any it does not offer.
export interface AdminProjectQuery {
  limit: number;
  offset: number;
  q?: string;
  sort?: string;
  order?: string;
  status?: string;
  plan?: string;
  owner?: string;
  flag?: string;
}

export interface AdminProjectPage {
  items: AdminProject[];
  total: number;
}

// A delete outlasts the request that started it, so the list is read again
// while any project on the page is still being deleted, until it is gone or
// shows why it stopped.
export const useAdminProjectsPage = (query: AdminProjectQuery, followMs = PROJECT_FOLLOW_MS) =>
  useQuery({
    queryKey: ['admin', 'projects', 'page', query],
    queryFn: async () => (await api.get<AdminProjectPage>('/admin/projects', { params: query })).data,
    placeholderData: keepPreviousData,
    staleTime: 10_000,
    refetchInterval: (q) => (q.state.data?.items.some((p) => p.status === 'DELETING') ? followMs : false),
  });

export const useClusterCapacity = () =>
  useQuery({
    queryKey: ['admin', 'capacity'],
    queryFn: async () => (await api.get<ClusterCapacity>('/capacity')).data,
    staleTime: 30_000,
  });

// The teardown outlasts what the edge waits for one request, so the server
// answers once the project is DELETING. The admin console is no member of the
// tenant's project, so the owner's project route cannot follow it: the project
// list does, and shows the step and reason of a delete that stopped.
export const useForceDropProject = () => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ projectId, reason }: { projectId: string; reason: string }) =>
      (await api.delete<{ status?: string }>(`/admin/projects/${projectId}`, { ...RESPOND_ASYNC, data: { reason } })).data,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['admin', 'projects'] });
      qc.invalidateQueries({ queryKey: ['admin', 'capacity'] });
      qc.invalidateQueries({ queryKey: ['instances'] });
    },
  });
};

// RevokeOrg answers 207 when some projects could not be dropped: the org is
// kept and the owner already blocked. Axios counts 207 as success, so the body is read.
export async function revokeOrgCascade(orgId: string, reason: string): Promise<void> {
  const response = await api.delete<{ failed?: string[] }>(`/admin/orgs/${orgId}`, { params: { cascade: true }, data: { reason } });
  const failed = response.data?.failed ?? [];
  if (failed.length > 0) {
    throw new Error(`${failed.length} project${failed.length === 1 ? '' : 's'} could not be dropped (${failed.join(', ')}). The organization was kept and its owner is already suspended; try again.`);
  }
}

export const useRevokeOrg = () => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ orgId, reason }: { orgId: string; reason: string }) => {
      await revokeOrgCascade(orgId, reason);
    },
    // A partial revoke still dropped some projects, so the lists are read again either way.
    onSettled: () => {
      qc.invalidateQueries({ queryKey: ['admin', 'projects'] });
      qc.invalidateQueries({ queryKey: ['admin', 'capacity'] });
      qc.invalidateQueries({ queryKey: ['orgs'] });
    },
  });
};

// Setting an org's plan is a console action: the platform does not belong to
// the org, so it names a reason and the change is audited (EXC-757).
export const useSetOrgTier = () => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ orgId, tier, reason }: { orgId: string; tier: string; reason: string }) => {
      await api.patch(`/admin/console/orgs/${orgId}/tier`, { tier, reason });
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['admin', 'console', 'orgs'] });
      qc.invalidateQueries({ queryKey: ['admin', 'capacity'] });
      qc.invalidateQueries({ queryKey: ['orgs'] });
    },
  });
};
