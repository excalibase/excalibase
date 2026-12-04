import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// The client addresses blocked at a project's public database port (EXC-923), as
// GET /api/projects/{projectId}/db-endpoint/bans/ serves them.
// enforced: refused at the port; stored: the allow-list wins, so the bans wait
// behind it; host-only: a single host has no public port to block at.
export type BanMode = 'enforced' | 'stored' | 'host-only';

export interface Ban {
  cidr: string;
  reason: string;
  origin: 'admin' | 'auto';
  note: string;
  createdBy: string;
  createdAt: string;
  expiresAt: string;
  hits: number;
}

export interface DbBans {
  projectId: string;
  mode: BanMode;
  max: number;
  publicEnabled: boolean;
  singleHost?: boolean;
  canChange: boolean;
  bans: Ban[];
}

export interface NewBan {
  cidr: string;
  hours: number;
  note: string;
}

const path = (projectId: string) => `/projects/${projectId}/db-endpoint/bans/`;
const key = (projectId: string) => ['db-bans', projectId];

export const useDbBans = (projectId: string, enabled: boolean) =>
  useQuery({
    queryKey: key(projectId),
    queryFn: async () => (await api.get<DbBans>(path(projectId))).data,
    enabled,
    retry: false,
    staleTime: 30_000,
  });

export const useAddBan = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (ban: NewBan) => (await api.post<DbBans>(path(projectId), ban)).data,
    onSuccess: (saved) => queryClient.setQueryData(key(projectId), saved),
  });
};

// The address travels as a query parameter: a CIDR's slash does not fit a path segment.
export const useLiftBan = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (cidr: string) => (await api.delete<DbBans>(path(projectId), { params: { cidr } })).data,
    onSuccess: (saved) => queryClient.setQueryData(key(projectId), saved),
  });
};
