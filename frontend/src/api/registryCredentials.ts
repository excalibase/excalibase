import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

export interface RegistryCredentialInput {
  registry: string;
  username: string;
  password: string;
}

const base = (projectId: string) => `/projects/${projectId}/registry-credentials`;
// A registry with a port keeps its colon literal: the gate refuses a %3A escape in the path.
export const registryPath = (projectId: string, registry: string) =>
  `${base(projectId)}/${encodeURIComponent(registry).replace(/%3A/gi, ':')}`;
const key = (projectId: string) => ['registry-credentials', projectId] as const;

// The server names registries only; a credential is never sent back.
export const listRegistryCredentials = async (projectId: string): Promise<string[]> =>
  (await api.get<Array<{ registry: string }>>(`${base(projectId)}/`)).data.map((e) => e.registry);

export const useRegistryCredentials = (projectId: string) =>
  useQuery({
    queryKey: key(projectId),
    queryFn: () => listRegistryCredentials(projectId),
    enabled: !!projectId,
  });

export const useSetRegistryCredential = (projectId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ registry, username, password }: RegistryCredentialInput) => {
      await api.put(registryPath(projectId, registry), { username, password });
    },
    onSettled: () => qc.invalidateQueries({ queryKey: key(projectId) }),
  });
};

export const useRemoveRegistryCredential = (projectId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (registry: string) => {
      await api.delete(registryPath(projectId, registry));
    },
    onSettled: () => qc.invalidateQueries({ queryKey: key(projectId) }),
  });
};
