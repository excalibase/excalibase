import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import { serverErrorMessage } from '../utils/serverError';

// ClusterSettings is the database as the control plane reads it off the
// cluster: disk, size, plan and the tenant's Postgres settings (EXC-492).
export interface ClusterSettings {
  projectId: string;
  tier: string;
  orgTier: string;
  storageSize: string;
  // The disk the plan starts with, and the most it may grow to.
  storageStart: string;
  storageLimit: string;
  // What the databases take on disk; null when it could not be read.
  storageUsedBytes: number | null;
  // Whether the caller may change size, plan or settings (Admin and up).
  canChange: boolean;
  instances: number;
  // True while a bigger disk could not be added to a copy of the database (EXC-1191).
  diskGrowFailed?: boolean;
  // True while a MySQL database's new copies are not yet full (EXC-1012).
  copiesFilling?: boolean;
  // The most copies one database may run on the organization's plan; 0 while choosing copies is off (EXC-952).
  maxCopies: number;
  // True for a one-copy database made before the one-per-machine rule was set at its first copy: growing it restarts the primary once (EXC-1025).
  growRestartsPrimary: boolean;
  // True when moving onto the organization's plan now takes the database away while it restarts (EXC-1086).
  planChangeRestarts: boolean;
  // The move planned for later; missed when it could not be made at its time.
  scheduledPlanChange?: { tier: string; at: string; missed: boolean };
  // Whether an Admin may add the read-only login: it is switched on and the project has none (EXC-955).
  readLoginOffered: boolean;
  // Whether the database sleeps when idle, and whether this platform and database allow the choice (EXC-996).
  serverless: boolean;
  serverlessOffered: boolean;
  cpu: string;
  memory: string;
  parameters: Record<string, string>;
  tunableParameters: string[];
}

const settingsKey = (projectId: string) => ['cluster-settings', projectId];

// How often the settings are read again while a disk that could not grow is shown: the server keeps trying.
export const DISK_GROW_POLL_MS = 15_000;

export const useClusterSettings = (projectId: string, enabled: boolean) =>
  useQuery({
    refetchInterval: (query) => (query.state.data?.diskGrowFailed || query.state.data?.copiesFilling ? DISK_GROW_POLL_MS : false),
    queryKey: settingsKey(projectId),
    queryFn: async () => (await api.get<ClusterSettings>(`/provision/${projectId}/cluster`)).data,
    enabled: enabled && !!projectId,
  });

// Each change answers the settings as they now are; the cache takes that
// answer rather than an outcome Studio assumed.
function useClusterChange<T>(projectId: string, send: (body: T) => Promise<ClusterSettings>) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: send,
    onSuccess: (settings) => {
      queryClient.setQueryData(settingsKey(projectId), settings);
      queryClient.invalidateQueries({ queryKey: ['instance', projectId] });
    },
  });
}

export const useResizeStorage = (projectId: string) =>
  useClusterChange<string>(
    projectId,
    async (size) =>
      (await api.post<ClusterSettings>(`/provision/${projectId}/storage`, { size })).data,
  );

// A plan change: now, now with a yes to the restart, at a later time, or dropping the planned one.
export interface TierChange {
  tier: string;
  acceptRestart?: boolean;
  at?: string;
  cancelScheduled?: boolean;
}

export const useChangeTier = (projectId: string) =>
  useClusterChange<TierChange>(
    projectId,
    async (change) =>
      (await api.post<ClusterSettings>(`/provision/${projectId}/tier`, change)).data,
  );

export const useSetCopies = (projectId: string) =>
  useClusterChange<number>(
    projectId,
    async (copies) =>
      (await api.put<ClusterSettings>(`/provision/${projectId}/copies`, { copies })).data,
  );

export const useSetServerless = (projectId: string) =>
  useClusterChange<boolean>(
    projectId,
    async (serverless) =>
      (await api.put<ClusterSettings>(`/provision/${projectId}/serverless`, { serverless })).data,
  );

export const useTuneParameters = (projectId: string) =>
  useClusterChange<Record<string, string>>(
    projectId,
    async (parameters) =>
      (await api.put<ClusterSettings>(`/provision/${projectId}/parameters`, { parameters })).data,
  );

// refusalMessage is the control plane's own reason for a refused change.
export function refusalMessage(error: unknown): string {
  return serverErrorMessage(error, 'The change was not made');
}
