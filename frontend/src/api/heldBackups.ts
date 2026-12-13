import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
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
  // Restorable: a new database can be loaded from it. Downloadable: it is one file with a download link.
  restorable?: boolean;
  downloadable?: boolean;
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

// The new database a restore is loading; it is RESTORING until its data is in, then ACTIVE.
export interface HeldRestoreStarted {
  databaseId: string;
  databaseName?: string;
  projectId: string;
  status: string;
}

// A short-lived link to the backup's file.
export interface HeldDownloadLink {
  url: string;
  expiresAt: string;
  filename: string;
}

interface HttpFailure {
  response?: { data?: { error?: string } };
}

// The server says plainly why a restore or download is refused (credit, plan, suspension, expiry), so its words are shown as sent.
export function heldBackupErrorText(err: unknown, fallback: string): string {
  return (err as HttpFailure)?.response?.data?.error || fallback;
}

// Restores one held backup into a NEW database of its project; nothing existing is changed.
export function useRestoreHeldBackup(orgId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async ({ backupId, databaseName }: { backupId: string; databaseName: string }) =>
      (await api.post<HeldRestoreStarted>(`/orgs/${orgId}/retained-backups/${encodeURIComponent(backupId)}/restore`,
        databaseName ? { databaseName } : {})).data,
    onSuccess: () => client.invalidateQueries({ queryKey: ['projects'] }),
  });
}

// Asks for a download link; the link is for the caller's own browser and is not kept.
export function useHeldBackupDownload(orgId: string) {
  return useMutation({
    gcTime: 0,
    mutationFn: async (backupId: string) =>
      (await api.post<HeldDownloadLink>(`/orgs/${orgId}/retained-backups/${encodeURIComponent(backupId)}/download-link`)).data,
  });
}
