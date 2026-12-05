import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// Previews of git-connected apps (EXC-660). A preview runs a pull request's code with no variable of the
// production app unless the owner lists it here.
export type PreviewVariableFrom = 'app' | 'own';
export type PreviewVariableKind = 'literal' | 'secret';

export interface PreviewVariable {
  name: string;
  from: PreviewVariableFrom;
  // Only an own variable has a kind; a secret's value is never sent back.
  kind?: PreviewVariableKind;
  value?: string;
}

export interface AppPreviewSettings {
  mode: string;
  variables?: PreviewVariable[];
}

const base = (projectId: string, appId: string) => `/projects/${projectId}/apps/${appId}/previews`;
const key = (projectId: string, appId: string) => ['app-previews', projectId, appId] as const;

export const useAppPreviewSettings = (projectId: string, appId: string, enabled: boolean) =>
  useQuery({
    queryKey: key(projectId, appId),
    queryFn: async () => (await api.get<AppPreviewSettings>(base(projectId, appId))).data,
    enabled: enabled && !!projectId && !!appId,
    retry: false,
  });

export function useSetAppPreviewVariables(projectId: string, appId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (variables: PreviewVariable[]) =>
      (await api.put<AppPreviewSettings>(`${base(projectId, appId)}/variables`, { variables }))
        .data,
    onSuccess: (settings) => client.setQueryData(key(projectId, appId), settings),
  });
}
