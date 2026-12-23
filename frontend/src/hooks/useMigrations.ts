import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { useProjectRead } from './useProjectGate';
import type { SqlFinding } from '../types/schema';

export interface MigrationRecord {
  id: string;
  projectId: string;
  version: string;
  name: string;
  description?: string;
  sql: string;
  // RUNNING: the migration runs in the background and answers by this record until it ends.
  status: 'APPLIED' | 'FAILED' | 'RUNNING';
  appliedAt?: string;
  startedAt?: string;
  executionTimeMs: number;
  errorMessage?: string;
  checksum: string;
  appliedBy?: string;
}

export interface MigrationRequest {
  version: string;
  name: string;
  description?: string;
  sql: string;
}

// How often the list is read again while a migration runs in the background.
export const MIGRATION_POLL_MS = 3000;

// The call waits up to 20 s for a short migration, after taking the database's lock; 30 s is not always enough.
export const MIGRATION_POST_TIMEOUT_MS = 60000;

const isRunning = (history: MigrationRecord[] | undefined) => history?.some((m) => m.status === 'RUNNING') ?? false;

// useMigrations reads the history, and again every few seconds for as long as one of its migrations is RUNNING.
export const useMigrations = (projectId: string, pollMs: number = MIGRATION_POLL_MS) => {
  const { ask } = useProjectRead(projectId, 'developer');
  return useQuery({
    queryKey: ['migrations', projectId],
    queryFn: async () => {
      const response = await api.get<MigrationRecord[]>(`/provision/${projectId}/migrations`);
      return response.data;
    },
    enabled: !!projectId && ask,
    refetchInterval: (query) => (isRunning(query.state.data) ? pollMs : false),
  });
};

export const useApplyMigration = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (request: MigrationRequest) => {
      const response = await api.post<MigrationRecord>(
        `/provision/${projectId}/migrations`,
        request,
        { timeout: MIGRATION_POST_TIMEOUT_MS },
      );
      return response.data;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['migrations', projectId] });
    },
  });
};

export interface MigrationPlanItem {
  version: string;
  name?: string;
  checksum: string;
  state: 'pending' | 'applied' | 'drifted';
  appliedChecksum?: string;
  advice?: SqlFinding[];
  safeSql?: string;
}

// usePlanMigration reads a migration against the history and the risk checker. Nothing runs.
export const usePlanMigration = (projectId: string) =>
  useMutation({
    mutationFn: async (request: MigrationRequest) => {
      const response = await api.post<{ migrations: MigrationPlanItem[] }>(
        `/provision/${projectId}/migrations/pending`,
        { migrations: [request] },
      );
      return response.data.migrations[0];
    },
  });

// nextMigrationVersion is V<n+1> over the highest V<n> an applied or running migration holds; a failed attempt holds no version.
export function nextMigrationVersion(history: MigrationRecord[]): string {
  const numbers = history
    .filter((m) => m.status === 'APPLIED' || m.status === 'RUNNING')
    .map((m) => /^V(\d+)$/.exec(m.version)?.[1])
    .filter((n): n is string => n !== undefined)
    .map(Number);
  return `V${Math.max(0, ...numbers) + 1}`;
}
