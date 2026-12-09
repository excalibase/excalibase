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

export type AppPreviewMode = 'off' | 'pull-requests';

export type AppPreviewStatus = 'BUILDING' | 'READY' | 'FAILED' | 'REMOVING';

// What an Admin may widen beyond the preview itself. Forks are never offered for an app: a preview is a running container.
export interface AppPreviewAccess {
  secrets: boolean;
  apiAccess: boolean;
  publicLinks: boolean;
}

export interface AppPreview {
  id: string;
  appId: string;
  number: number;
  hostname: string;
  status: AppPreviewStatus;
  commitSha: string;
  deployedSha?: string;
  failureReason?: string;
  createdAt: string;
  updatedAt: string;
  // When the sweep removes the preview if nothing is pushed first; absent once its removal has begun.
  expiresAt?: string;
  // Whether the preview's address is on the project's CORS list now; absent when the server could not tell.
  apiAccess?: 'applied' | 'not applied';
}

// The settings routes answer the first three groups; the read adds the previews and the plan's use. A save
// answers the settings only, so a cached overview is merged with it, never replaced.
export interface AppPreviewSettings extends Partial<AppPreviewAccess> {
  mode: string;
  variables?: PreviewVariable[];
  // Whether an Admin let previews read the project's database through a read-only login of their own; off when absent.
  databaseRead?: boolean;
  previews?: AppPreview[];
  used?: number;
  max?: number;
}

const base = (projectId: string, appId: string) => `/projects/${projectId}/apps/${appId}/previews`;
const key = (projectId: string, appId: string) => ['app-previews', projectId, appId] as const;

export const useAppPreviewSettings = (projectId: string, appId: string, enabled: boolean) =>
  useQuery({
    queryKey: key(projectId, appId),
    queryFn: async () => (await api.get<AppPreviewSettings>(base(projectId, appId))).data,
    enabled: enabled && !!projectId && !!appId,
    retry: false,
    refetchInterval: (query) =>
      query.state.data?.previews?.some((preview) => BUSY.has(preview.status)) ? 5000 : false,
  });

export function useSetAppPreviewVariables(projectId: string, appId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (variables: PreviewVariable[]) =>
      (await api.put<AppPreviewSettings>(`${base(projectId, appId)}/variables`, { variables }))
        .data,
    onSuccess: (settings) => mergeSettings(client, projectId, appId, settings),
  });
}

function mergeSettings(
  client: ReturnType<typeof useQueryClient>,
  projectId: string,
  appId: string,
  settings: AppPreviewSettings,
) {
  client.setQueryData<AppPreviewSettings>(key(projectId, appId), (held) => ({ ...held, ...settings }));
}

const BUSY = new Set<AppPreviewStatus>(['BUILDING', 'REMOVING']);

export function useSetAppPreviewMode(projectId: string, appId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (mode: AppPreviewMode) =>
      (await api.put<AppPreviewSettings>(`${base(projectId, appId)}/mode`, { mode })).data,
    onSuccess: (settings) => mergeSettings(client, projectId, appId, settings),
  });
}

export function useSetAppPreviewAccess(projectId: string, appId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (access: AppPreviewAccess) =>
      (await api.put<AppPreviewSettings>(`${base(projectId, appId)}/access`, access)).data,
    onSuccess: (settings) => mergeSettings(client, projectId, appId, settings),
  });
}

export function useSetAppPreviewDatabase(projectId: string, appId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (enabled: boolean) =>
      (await api.put<AppPreviewSettings>(`${base(projectId, appId)}/database`, { enabled })).data,
    onSuccess: (settings) => mergeSettings(client, projectId, appId, settings),
  });
}

export function useRemoveAppPreview(projectId: string, appId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (previewId: string) => {
      await api.delete(`${base(projectId, appId)}/${previewId}`);
    },
    onSuccess: () => client.invalidateQueries({ queryKey: key(projectId, appId) }),
  });
}
