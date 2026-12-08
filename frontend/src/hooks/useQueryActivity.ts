import { useMutation, useQuery, useQueryClient, keepPreviousData } from '@tanstack/react-query';
import { api } from '../api/client';
import { activityPath, cancelPath, explainPath, type ActivityReport } from '../utils/queryActivity';

export const useQueryActivity = (projectId: string) =>
  useQuery({
    queryKey: ['query-activity', projectId],
    queryFn: async () => (await api.get<ActivityReport>(activityPath(projectId))).data,
    enabled: !!projectId,
    refetchInterval: 5_000,
    placeholderData: keepPreviousData,
  });

export function useCancelQuery(projectId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (target: { pid: number; backendStart: string }) => {
      await api.post(cancelPath(projectId), target);
    },
    onSettled: () => client.invalidateQueries({ queryKey: ['query-activity', projectId] }),
  });
}

interface PlanAnswer {
  rows?: unknown[][];
  error?: string;
}

// The plan of one statement as lines of text; a plan is never run for real.
export function useExplain(projectId: string) {
  return useMutation({
    mutationFn: async (query: string) => {
      const { data } = await api.post<PlanAnswer>(explainPath(projectId), { query });
      if (data.error) throw new Error(data.error);
      return (data.rows ?? []).map((row) => String(row[0] ?? ''));
    },
  });
}
