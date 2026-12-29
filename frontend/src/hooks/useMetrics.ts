import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import type { DatabaseMetrics, MetricsHistory } from '../types';

/**
 * Get current metrics snapshot
 */
export const useCurrentMetrics = (projectId: string) => {
  return useQuery({
    queryKey: ['metrics', projectId, 'current'],
    queryFn: async () => {
      const response = await api.get<DatabaseMetrics>(`/provision/${projectId}/metrics/current`);
      return response.data;
    },
    enabled: !!projectId,
    refetchInterval: 10000, // Fallback polling every 10 seconds
  });
};

/**
 * Get metrics history
 */
export const useMetricsHistory = (projectId: string, limit: number = 50) => {
  return useQuery({
    queryKey: ['metrics', projectId, 'history', limit],
    queryFn: async () => {
      const response = await api.get<MetricsHistory>(`/provision/${projectId}/metrics/history?limit=${limit}`);
      return response.data;
    },
    enabled: !!projectId,
  });
};
