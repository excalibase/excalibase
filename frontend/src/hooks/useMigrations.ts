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
  status: 'APPLIED' | 'FAILED';
  appliedAt: string;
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

export const useMigrations = (projectId: string) => {
  const { ask } = useProjectRead(projectId, 'developer');
  return useQuery({
    queryKey: ['migrations', projectId],
    queryFn: async () => {
      const response = await api.get<MigrationRecord[]>(`/provision/${projectId}/migrations`);
      return response.data;
    },
    enabled: !!projectId && ask,
  });
};

export const useApplyMigration = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (request: MigrationRequest) => {
      const response = await api.post<MigrationRecord>(
        `/provision/${projectId}/migrations`,
        request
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

// nextMigrationVersion is V<n+1> over the highest V<n> an applied migration holds; a failed attempt holds no version.
export function nextMigrationVersion(history: MigrationRecord[]): string {
  const numbers = history
    .filter((m) => m.status === 'APPLIED')
    .map((m) => /^V(\d+)$/.exec(m.version)?.[1])
    .filter((n): n is string => n !== undefined)
    .map(Number);
  return `V${Math.max(0, ...numbers) + 1}`;
}
