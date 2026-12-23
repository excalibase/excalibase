import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { api } from '../api/client';
import { shouldRetryStatus, statusRetryDelay } from '../api/statusRetry';
import { useUnsavedVaultKeys } from '../stores/unsaved-vault-keys';

interface VaultStatus {
  initialized: boolean;
  sealed: boolean;
  threshold?: number;
  shares?: number;
  progress?: number;
  type?: string;
  // How the vault is opened after a restart: awskms, manual or plaintext.
  unsealProvider?: string;
}

interface VaultInitResult {
  shares: string[];
  threshold: number;
}

interface VaultUnsealResult {
  sealed: boolean;
  progress: number;
  threshold: number;
}

interface VaultListResponse {
  paths: string[];
}

export function useVaultStatus() {
  return useQuery<VaultStatus>({
    queryKey: ['vault', 'status'],
    queryFn: async () => {
      const { data } = await api.get('/vault/status');
      return data;
    },
    staleTime: 5_000,
    retry: shouldRetryStatus,
    retryDelay: statusRetryDelay,
    refetchInterval: (q) => (q.state.data?.sealed ? 5_000 : false),
  });
}

export function useInitVault() {
  const queryClient = useQueryClient();
  return useMutation<VaultInitResult, Error, { shares: number; threshold: number }>({
    mutationFn: async ({ shares, threshold }) => {
      const { data } = await api.post<VaultInitResult>('/vault/init', { shares, threshold });
      return data;
    },
    onSuccess: ({ shares, threshold }) => {
      // Kept before the status is asked again: the new status may say that set-up is complete.
      useUnsavedVaultKeys.getState().keep({ shares, threshold });
      queryClient.invalidateQueries({ queryKey: ['vault', 'status'] });
    },
  });
}

export function useUnsealVault() {
  const queryClient = useQueryClient();
  return useMutation<VaultUnsealResult, Error, string>({
    mutationFn: async (share) => {
      const { data } = await api.post<VaultUnsealResult>('/vault/unseal', { share });
      return data;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['vault', 'status'] });
    },
  });
}

// The names of one project's secrets, for its admins. The values stay on the vault's own routes.
export function useProjectSecretNames(projectId: string) {
  return useQuery<string[]>({
    queryKey: ['vault', 'secrets', projectId],
    queryFn: async () => {
      const { data } = await api.get<VaultListResponse>(`/provision/${encodeURIComponent(projectId)}/secrets`);
      return data.paths;
    },
    staleTime: 30_000,
  });
}

export function useVaultSecret(path: string | null) {
  return useQuery<Record<string, string>>({
    queryKey: ['vault', 'secret', path],
    queryFn: async () => {
      if (!path) throw new Error('No path');
      const { data } = await api.get(`/vault/secrets/${path}`);
      return data;
    },
    enabled: !!path,
    staleTime: 0, // always fresh when revealed
  });
}

export function useDeleteVaultSecret() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (path: string) => {
      await api.delete(`/vault/secrets/${path}`);
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ['vault', 'secrets'] });
    },
  });
}
