import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { isActive, type Backfill, type StartBackfill } from '../types/backfill';

const POLL_MS = 2000;

const path = (projectId: string) => `/schema/${encodeURIComponent(projectId)}/backfills`;

// The project's backfills, refreshed while one is running.
export const useBackfills = (projectId: string, enabled: boolean) =>
  useQuery({
    queryKey: ['backfills', projectId],
    queryFn: async () => (await api.get<Backfill[]>(path(projectId))).data,
    enabled: enabled && !!projectId,
    refetchInterval: (query) => (query.state.data?.some(isActive) ? POLL_MS : false),
  });

function useBackfillAction<T>(projectId: string, send: (input: T) => Promise<unknown>) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: send,
    onSuccess: () => client.invalidateQueries({ queryKey: ['backfills', projectId] }),
  });
}

export const useStartBackfill = (projectId: string) =>
  useBackfillAction(projectId, (input: StartBackfill) => api.post(path(projectId), input));

export const useStopBackfill = (projectId: string) =>
  useBackfillAction(projectId, (id: string) => api.post(`${path(projectId)}/${encodeURIComponent(id)}/stop`));

export const useContinueBackfill = (projectId: string) =>
  useBackfillAction(projectId, (id: string) => api.post(`${path(projectId)}/${encodeURIComponent(id)}/continue`));
