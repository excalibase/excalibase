import { useQuery, useMutation, useQueryClient, keepPreviousData } from '@tanstack/react-query';
import { useCallback, useEffect } from 'react';
import { api } from '../api/client';
import { useSSE } from './useSSE';
import { useProjectRead } from './useProjectGate';
import { mergeLogText, newestLogTime } from '../utils/logMerge';
import { PROJECT_FOLLOW_MS, RESPOND_ASYNC, settleProject } from './projectFollow';
import type { DatabaseInstance, DatabaseSettings, ProvisioningRequest, CredentialsResponse, BackupConfig, BackupInfo, RotatedCredentials, WithPassword } from '../types';

const TRANSITIONAL_STATUSES: ReadonlySet<string> = new Set(['PROVISIONING', 'RESUMING', 'PAUSING']);
const INSTANCES_POLL_MS = 3000;

export const useInstances = (enabled = true) => {
  return useQuery({
    enabled,
    queryKey: ['instances'],
    queryFn: async () => {
      const response = await api.get<DatabaseInstance[]>('/provision');
      return response.data;
    },
    // Fresh for 30 seconds, but while a project is pausing, resuming or being
    // set up the list is refetched until none is, so a row never stays on its
    // transitional label.
    staleTime: 30000,
    refetchInterval: (query) => (Array.isArray(query.state.data) && query.state.data.some((p) => TRANSITIONAL_STATUSES.has(p.status)) ? INSTANCES_POLL_MS : false),
  });
};

export const useInstance = (projectId: string) => {
  return useQuery({
    queryKey: ['instance', projectId],
    queryFn: async () => {
      const response = await api.get<DatabaseInstance>(`/provision/${projectId}`);
      return response.data;
    },
    enabled: !!projectId,
    refetchInterval: 3000, // Poll more frequently for single instance
  });
};

/**
 * Real-time SSE hook for provisioning updates
 * Replaces polling with Server-Sent Events
 */
export const useInstanceSSE = (projectId: string) => {
  const queryClient = useQueryClient();

  const handleMessage = useCallback((instance: DatabaseInstance) => {
    // Update React Query cache with new data
    queryClient.setQueryData(['instance', projectId], instance);

    // Also update the instances list
    queryClient.setQueryData<DatabaseInstance[]>(['instances'], (old) => {
      if (!old) return [instance];
      const index = old.findIndex((i) => i.projectId === projectId);
      if (index === -1) return [...old, instance];
      const updated = [...old];
      updated[index] = instance;
      return updated;
    });
  }, [projectId, queryClient]);

  return useSSE<DatabaseInstance>(
    projectId ? `/provision/${projectId}/events` : null,
    handleMessage,
    { enabled: !!projectId },
  );
};

export const useCredentials = (projectId: string) => {
  const { ask } = useProjectRead(projectId, 'admin');
  return useQuery({
    queryKey: ['credentials', projectId],
    queryFn: async () => {
      const response = await api.get<CredentialsResponse>(`/provision/${projectId}/credentials`);
      return response.data;
    },
    enabled: !!projectId && ask,
  });
};

// Resets the owner password: the customer's own, or a generated one when
// blank. The new password is in the answer this once; the hook keeps nothing.
export const useResetPassword = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (chosenPassword: string) => {
      const url = `/provision/${projectId}/credentials/rotate`;
      const response = chosenPassword
        ? await api.post<RotatedCredentials>(url, { password: chosenPassword })
        : await api.post<RotatedCredentials>(url);
      return response.data;
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: ['credentials', projectId] }),
  });
};

export const useProvisionDatabase = () => {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (request: ProvisioningRequest) => {
      // A build outlasts one request: the answer comes once the project exists
      // (PROVISIONING) and the project page follows its status to ACTIVE or FAILED.
      const response = await api.post<WithPassword<DatabaseInstance>>('/provision', request, {
        headers: { Prefer: 'respond-async' },
      });
      return response.data;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
    },
  });
};

// A database to delete, and whether the page told the user it is its project's last one (undefined: nothing was said).
export interface DeleteTarget {
  readonly projectId: string;
  readonly lastDatabase?: boolean;
  // What the window told the user about the backups: true deletes them with the project, false keeps them 14 days.
  readonly confirmDeleteBackups?: boolean;
  // true skips the 7-day wait and deletes the backups too; the server wants the project's id typed with it.
  readonly deleteNow?: boolean;
  // true deletes with no last backup, chosen after one could not be made.
  readonly withoutLastBackup?: boolean;
}

// A project holding data is stopped (backup first) before its grace period;
// the answer comes once the stop is recorded and the project is followed
// until it is PENDING_DELETION, or fails with the reason the server records.
export const useDeprovisionDatabase = (followMs = PROJECT_FOLLOW_MS) => {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (target: string | DeleteTarget) => {
      const { projectId, lastDatabase, confirmDeleteBackups, deleteNow, withoutLastBackup } = typeof target === 'string' ? ({ projectId: target } as DeleteTarget) : target;
      // What the page told the user about the project's other databases; the server refuses a delete that finds otherwise.
      // What it told the user about the backups goes the same way; absent leaves the server's recorded choice as it is.
      // Delete now carries the project id the person typed to confirm it, and always deletes the backups.
      const data = {
        ...(lastDatabase === undefined ? {} : { lastDatabase }),
        ...(confirmDeleteBackups === undefined && !deleteNow ? {} : { confirmDeleteBackups: confirmDeleteBackups || deleteNow === true }),
        ...(deleteNow ? { deleteNow: true, confirm: projectId } : {}),
        ...(withoutLastBackup ? { withoutLastBackup: true } : {}),
      };
      const config = Object.keys(data).length === 0 ? RESPOND_ASYNC : { ...RESPOND_ASYNC, data };
      const response = await api.delete<{ status?: string }>(`/provision/${projectId}`, config);
      return settleProject(projectId, 'deletion', response, followMs);
    },
    // Also after a failure: the project may read differently now, as a deletion the server goes on with does.
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
      queryClient.invalidateQueries({ queryKey: ['project'] });
    },
  });
};

export const useSetDeletionProtection = () => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ projectId, enabled }: { projectId: string; enabled: boolean }) => {
      await api.patch(`/provision/${projectId}/deletion-protection`, { enabled });
    },
    onSuccess: (_data, { projectId }) => {
      queryClient.invalidateQueries({ queryKey: ['project', projectId] });
      queryClient.invalidateQueries({ queryKey: ['instances'] });
    },
  });
};

export const useCancelDeletion = () => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (projectId: string) => {
      await api.post(`/provision/${projectId}/deletion/cancel`);
    },
    // Every read of a leaving project was refused, so all of them are read again, not only the record.
    onSuccess: () => queryClient.invalidateQueries(),
  });
};

interface PauseResponse {
  projectId: string;
  status: string;
  pauseReason?: string;
}

// Pause and resume answer once they are recorded (PAUSING, RESUMING) and are
// followed until the project is PAUSED or ACTIVE, or names why not.
export const usePauseProject = (followMs = PROJECT_FOLLOW_MS) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ projectId, reason }: { projectId: string; reason?: string }) => {
      const response = await api.post<PauseResponse>(
        `/provision/${projectId}/pause`,
        { reason: reason ?? 'manual' },
        RESPOND_ASYNC,
      );
      return settleProject(projectId, 'pause', response, followMs);
    },
    onSuccess: (_, vars) => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
      queryClient.invalidateQueries({ queryKey: ['instance', vars.projectId] });
      // SettingsPage queryKey is ['project', projectId] — invalidate that
      // too so the page repaints with the new status without a manual refresh.
      queryClient.invalidateQueries({ queryKey: ['project', vars.projectId] });
    },
  });
};

export const useResumeProject = (followMs = PROJECT_FOLLOW_MS) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (projectId: string) => {
      const response = await api.post<PauseResponse>(`/provision/${projectId}/resume`, undefined, RESPOND_ASYNC);
      return settleProject(projectId, 'resume', response, followMs);
    },
    onSuccess: (_, projectId) => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
      queryClient.invalidateQueries({ queryKey: ['instance', projectId] });
      queryClient.invalidateQueries({ queryKey: ['project', projectId] });
    },
  });
};

// UpgradeResponse is the project as the control plane holds it after the
// patch, not an outcome Studio assumed. The rolling restart it triggers is
// asynchronous, so `status` is what has actually been observed so far.
export interface UpgradeResponse {
  projectId: string;
  status: string;
  currentStage?: string;
  // One of the two, by engine.
  postgresVersion?: string;
  mysqlVersion?: string;
}

// useUpgradeMinorVersion moves a project onto the newest patch of the major it
// already runs. The major is not sent: the control plane reads it off the
// project, so no call from here can move a project between majors.
export const useUpgradeMinorVersion = () => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (projectId: string) => {
      const response = await api.post<UpgradeResponse>(`/provision/${projectId}/upgrade`);
      return response.data;
    },
    onSuccess: (_, projectId) => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
      queryClient.invalidateQueries({ queryKey: ['instance', projectId] });
      queryClient.invalidateQueries({ queryKey: ['project', projectId] });
    },
  });
};

export const useConfigureBackup = () => {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({ projectId, config }: { projectId: string; config: BackupConfig }) => {
      const response = await api.post(`/provision/${projectId}/backup/configure`, config);
      return response.data;
    },
    onSuccess: (_, variables) => {
      queryClient.invalidateQueries({ queryKey: ['instance', variables.projectId] });
    },
  });
};

export const useTriggerBackup = () => {
  return useMutation({
    mutationFn: async (projectId: string) => {
      const response = await api.post(`/provision/${projectId}/backup/trigger`);
      return response.data;
    },
  });
};

// What GET /backup/list answers. restoreWindow is set for MySQL, whose
// point-in-time reach is bounded by its oldest and newest runs.
export interface BackupList {
  backups: BackupInfo[];
  backupEnabled: boolean;
  schedule: string;
  retentionDays: number;
  restoreWindow?: { earliest: string; latest: string; gaps?: { from: string; to: string }[] };
  // The newest completed backup: where a restore with no time and no backup chosen goes back to.
  latestBackup?: { id: string; at: string } | null;
  // Set when no backup has finished for more than a day.
  backupStanding?: 'overdue';
}

export const useListBackups = (projectId: string) => {
  const { ask } = useProjectRead(projectId, 'admin');
  return useQuery({
    queryKey: ['backups', projectId],
    queryFn: async () => {
      const response = await api.get<BackupList>(
        `/provision/${projectId}/backup/list`
      );
      return response.data;
    },
    enabled: !!projectId && ask,
  });
};

export type RestoreMode = 'new_project' | 'in_place';

export interface RestoreRequest {
  // Display name for the restored project. The project id is generated by
  // the platform and returned on the restore job. Not sent in place.
  newProjectName?: string;
  targetTime?: string;       // RFC 3339 with a zone, e.g. "2024-01-15T12:00:00.000Z" — leave blank for full restore
  backupId?: string;
  // in_place replaces this project's own database; it needs confirmReplace.
  mode?: RestoreMode;
  confirmReplace?: boolean;
}

// What POST /restore answers: a restore job (RUNNING, then COMPLETED or FAILED)
// when restores run in the background, or the new project when they do not.
export interface RestoreResult {
  id?: string;
  status?: string;
  newProjectId?: string;
  newProjectName?: string;
  projectId?: string;
  mode?: RestoreMode;
  currentStep?: string;
  failureReason?: string;
  message?: string;
}

export const RESTORE_RUNNING = 'RUNNING';

// The code a copy refused for want of a project slot carries.
export const RESTORE_LIMIT_CODE = 'project_limit_reached';

// Polls a started restore until it completes or fails.
export const useRestoreJob = (projectId: string, jobId: string | undefined) => {
  const queryClient = useQueryClient();
  const job = useQuery({
    queryKey: ['restoreJob', projectId, jobId],
    queryFn: async () => {
      const response = await api.get<RestoreResult>(`/provision/${projectId}/backup/restore/${jobId}`);
      return response.data;
    },
    enabled: !!projectId && !!jobId,
    refetchInterval: (query) => (query.state.data?.status === RESTORE_RUNNING ? 3000 : false),
  });
  // A database replaced in place changes everything the project's pages show.
  const replaced = job.data?.mode === 'in_place' && job.data.status === 'COMPLETED';
  const created = job.data?.mode === 'new_project' && job.data.status === 'COMPLETED';
  useEffect(() => {
    if (replaced) queryClient.invalidateQueries();
  }, [replaced, queryClient]);
  // A copy finished building: it joins the projects list now, not at submission.
  useEffect(() => {
    if (created) queryClient.invalidateQueries({ queryKey: ['instances'] });
  }, [created, queryClient]);
  return job;
};

export const useRestoreFromBackup = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (request: RestoreRequest) => {
      const response = await api.post<RestoreResult>(
        `/provision/${projectId}/backup/restore`, request
      );
      return response.data;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
    },
  });
};

// A copy of this database into a new project (EXC-667): as it is now, its
// latest backup, or a time. The answer is a restore job, polled like one.
export type CopyPoint = 'now' | 'latest' | 'time';

export interface CopyRequest {
  name: string;
  point: CopyPoint;
  // RFC 3339 with a zone; only with point 'time'.
  targetTime?: string;
}

export const useCopyDatabase = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (request: CopyRequest) => {
      const response = await api.post<RestoreResult>(`/provision/${projectId}/backup/copy`, request);
      return response.data;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
    },
  });
};

export interface LogQuery {
  /** How far back stored logs are searched: 1h, 6h, 24h or 7d. */
  since?: string;
  /** Kept lines contain this, ignoring case; the server searches stored logs with it. */
  search?: string;
  /** Fetch again every few seconds; on unless said otherwise. */
  live?: boolean;
}

export interface LogPage {
  logs: string;
  /** How long the project's plan keeps logs; absent when the plan does not decide it (EXC-659). */
  retentionHours?: number;
  /** Why this install has no log search, when it has none: not a failure (a single host with host monitoring off). */
  notOffered?: string;
}

const RANGE_HOURS: Readonly<Record<string, number>> = { '1h': 1, '6h': 6, '24h': 24, '7d': 168 };
// When no held line states a time, a poll asks from a little before the last read: the store gets lines late.
const UNTIMED_POLL_OVERLAP_MS = 60_000;

export const useLogSearch = (projectId: string, lines: number = 100, { since, search, live = true }: LogQuery = {}) => {
  const queryClient = useQueryClient();
  const queryKey = ['logs', projectId, lines, since ?? '', search ?? ''];
  return useQuery({
    queryKey,
    // With lines already held for this very question, a fetch is a poll: it asks from the last one and adds (EXC-1266).
    queryFn: async () => {
      const held = queryClient.getQueryData<LogPage>(queryKey);
      const after = held && !held.notOffered
        ? newestLogTime(held.logs) ?? (queryClient.getQueryState(queryKey)?.dataUpdatedAt ?? 0) - UNTIMED_POLL_OVERLAP_MS
        : null;
      const params = new URLSearchParams({ lines: String(lines) });
      if (since) params.set('since', since);
      if (search) params.set('q', search);
      if (after) params.set('after', String(after));
      const { data } = await api.get<LogPage>(`/provision/${projectId}/logs?${params.toString()}`);
      if (!held || !after || data.notOffered) return data;
      const rangeStart = Date.now() - (RANGE_HOURS[since ?? '1h'] ?? 1) * 3_600_000;
      return { ...data, logs: mergeLogText(held.logs, data.logs, lines, rangeStart) };
    },
    enabled: !!projectId,
    refetchInterval: live ? 15000 : false,
    // A new term keeps the current lines on screen while the search runs.
    placeholderData: keepPreviousData,
  });
};

export const useLogs = (projectId: string, lines: number = 100, query: LogQuery = {}) => {
  const result = useLogSearch(projectId, lines, query);
  return { ...result, data: result.data?.logs };
};

// Adds the database to a project created without one. The build outlasts one
// request, so the answer comes once the project is PROVISIONING and the project
// page follows it; a server that still answers when done returns the project
// as the add left it, with its database or the failure named.
export const useAddDatabase = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (settings: DatabaseSettings) => {
      const response = await api.post<WithPassword<DatabaseInstance>>(`/provision/${projectId}/database`, settings, {
        headers: { Prefer: 'respond-async' },
      });
      return response.data;
    },
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
      queryClient.invalidateQueries({ queryKey: ['instance', projectId] });
      queryClient.invalidateQueries({ queryKey: ['project', projectId] });
    },
  });
};

// Builds a failed project's database again (EXC-762). The build outlasts one
// request, so the answer comes once the project is PROVISIONING; the project
// page follows it. The new owner password is in the answer this once.
export const useRetryFailedProject = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    // The answer carries the password: drop it from the mutation cache as soon as nothing observes it.
    gcTime: 0,
    mutationFn: async () => {
      const response = await api.post<WithPassword<DatabaseInstance>>(`/provision/${projectId}/retry`, undefined, RESPOND_ASYNC);
      return response.data;
    },
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['instances'] });
      queryClient.invalidateQueries({ queryKey: ['instance', projectId] });
      queryClient.invalidateQueries({ queryKey: ['project', projectId] });
    },
  });
};
