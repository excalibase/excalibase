import { useQuery } from '@tanstack/react-query';
import { api } from './client';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';

// What the held-backups routes answer (EXC-944): a deleted project's service backups, kept before the purge.
export interface HeldBackup {
  id: string;
  projectId: string;
  projectName: string;
  kind: string;
  serviceId: string;
  type: string;
  status: string;
  sizeBytes: number;
  takenAt: string;
  deletedAt: string;
  retainedUntil: string;
}

// The list and how many days the platform holds a deleted project's backups.
export interface HeldBackups {
  backups: HeldBackup[];
  retentionDays: number;
}

export const heldBackupsKey = (orgId: string | undefined) => ['held-backups', orgId] as const;

// The org's held backups, read only while project containers are on. `data` is undefined while off, loading or failed.
export function useHeldBackups(orgId: string | undefined) {
  const feature = useFeatureEnabled('projectcontainers');
  const query = useQuery({
    queryKey: heldBackupsKey(orgId),
    queryFn: async () => (await api.get<HeldBackups>(`/orgs/${orgId}/retained-backups`)).data,
    enabled: feature.enabled && Boolean(orgId),
    staleTime: 15_000,
  });
  return { ...query, featureOn: feature.enabled };
}
