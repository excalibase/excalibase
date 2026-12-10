import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// The weekly window the automatic minor updates run in, in UTC (EXC-751).
export interface MaintenanceWindow {
  // "<weekday> HH:MM", for example "sunday 02:00".
  window: string;
  durationMinutes: number;
  // The shortest window the server accepts: a roll and its rollback must fit.
  minDurationMinutes?: number;
  // True when the stored window is under the minimum, so no update can run in it.
  windowTooShort?: boolean;
  autoMinorVersionUpgrade: boolean;
  // When the window next opens; absent while the updates are off.
  nextRunAt?: string;
  // Why the updates last left the database alone.
  lastSkip?: { reason: string; at: string };
}

export type MaintenanceWindowChange = Pick<MaintenanceWindow, 'window' | 'durationMinutes' | 'autoMinorVersionUpgrade'>;

const windowKey = (projectId: string) => ['maintenance-window', projectId];

export const useMaintenanceWindow = (projectId: string) =>
  useQuery({
    queryKey: windowKey(projectId),
    queryFn: async () => (await api.get<MaintenanceWindow>(`/provision/${projectId}/maintenance-window`)).data,
    enabled: !!projectId,
  });

export function useSetMaintenanceWindow(projectId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (change: MaintenanceWindowChange) => {
      await api.put(`/provision/${projectId}/maintenance-window`, change);
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: windowKey(projectId) }),
  });
}
