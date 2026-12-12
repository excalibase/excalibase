import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// A project's shared variables (EXC-868): values its apps take by writing ${{ shared.NAME }} in a
// variable. The server returns a value only to a Developer or above on a token that can write.
export interface SharedVariable {
  name: string;
  // Absent for a Viewer: the list then holds names only.
  value?: string;
}

export interface SharedVariables {
  projectId: string;
  valuesVisible: boolean;
  canChange: boolean;
  max: number;
  variables: SharedVariable[];
}

const sharedKey = (projectId: string) => ['shared-variables', projectId];
const sharedPath = (projectId: string) => `/projects/${projectId}/shared-variables`;

export const useSharedVariables = (projectId: string) =>
  useQuery({
    queryKey: sharedKey(projectId),
    queryFn: async () => (await api.get<SharedVariables>(`${sharedPath(projectId)}/`)).data,
    enabled: !!projectId,
    retry: false,
  });

export const useSetSharedVariable = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ name, value }: { name: string; value: string }) =>
      (await api.put<{ name: string; created: boolean }>(`${sharedPath(projectId)}/${encodeURIComponent(name)}`, { value })).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: sharedKey(projectId) }),
  });
};

export const useDeleteSharedVariable = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (name: string) =>
      (await api.delete<{ name: string; deleted: boolean }>(`${sharedPath(projectId)}/${encodeURIComponent(name)}`)).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: sharedKey(projectId) }),
  });
};
