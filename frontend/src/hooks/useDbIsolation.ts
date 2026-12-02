import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { getIsolationStatus, moveDatabase, type IsolationAction } from '../api/adminDbIsolation';

const STATUS_KEY = ['admin', 'db-isolation'];

// Asked for only while the flag is on, so a server with it off is never called.
export const useIsolationStatus = (enabled: boolean) =>
  useQuery({ queryKey: STATUS_KEY, queryFn: getIsolationStatus, enabled, staleTime: 30_000, retry: false });

export function useMoveDatabase(projectId: string, action: IsolationAction) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (reason: string) => moveDatabase(projectId, action, reason),
    onSettled: () => client.invalidateQueries({ queryKey: STATUS_KEY }),
  });
}
