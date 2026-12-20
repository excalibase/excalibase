import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import type { SshTarget } from '../utils/sshCommands';

// A project's SSH tunnel switch and how to connect (EXC-966). The address, the fingerprint and the targets
// are the server's; Studio prints what it is told.
export interface SshTunnelAccess {
  readonly status: 'ready' | 'not_configured' | 'unavailable';
  readonly host?: string;
  readonly port?: number;
  readonly user?: string;
  readonly hostKeyFingerprint?: string;
  readonly knownHostsLine?: string;
  readonly targets?: readonly SshTarget[];
}

export interface SshTunnel {
  readonly enabled: boolean;
  readonly tunnelIgnoresAllowList: boolean;
  readonly canChange: boolean;
  readonly access?: SshTunnelAccess;
}

const path = (projectId: string) => `/projects/${encodeURIComponent(projectId)}/ssh-tunnel/`;
const queryKey = (projectId: string) => ['ssh-tunnel', projectId];

export const useSshTunnel = (projectId: string, enabled: boolean) =>
  useQuery({
    queryKey: queryKey(projectId),
    queryFn: async () => (await api.get<SshTunnel>(path(projectId))).data,
    enabled,
    retry: false,
  });

export function useSetSshTunnel(projectId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (want: { enabled: boolean; tunnelIgnoresAllowList: boolean }) =>
      (await api.put<SshTunnel>(path(projectId), want)).data,
    onSuccess: (saved) => client.setQueryData(queryKey(projectId), saved),
  });
}
