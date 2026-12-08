import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';
import type { DatabaseInstance, DatabaseSettings, WithPassword } from '../types';

// What GET /projects answers per project container (EXC-943), and what its services are.
export interface ContainerService {
  kind: string;
  id: string;
  name: string;
  status: string;
}

// Why the last add of a database failed; the customer reads the message, never the raw reason.
export interface ContainerAddFailure {
  kind: string;
  message?: string;
  reason?: string;
  at: string;
}

export interface ProjectContainer {
  id: string;
  orgId: string;
  name: string;
  status: string;
  namespace: string;
  createdAt: string;
  services: ContainerService[];
  addFailure?: ContainerAddFailure;
}

export const PROVISIONING = 'PROVISIONING';
const POLL_MS = 3000;
const containersKey = ['project-containers'] as const;

export const isBuilding = (container: ProjectContainer | undefined): boolean =>
  container?.services.some((service) => service.status === PROVISIONING) ?? false;

const listContainers = async () => (await api.get<ProjectContainer[]>('/projects')).data;

// The caller's project containers, asked for only while projectcontainers is on.
export function useProjectContainers() {
  const feature = useFeatureEnabled('projectcontainers');
  const query = useQuery({ queryKey: containersKey, queryFn: listContainers, enabled: feature.enabled });
  return { containers: query.data ?? [], featureOn: feature.enabled };
}

// The container whose services hold this database, if any.
export const containerOfDatabase = (containers: readonly ProjectContainer[], databaseId: string): ProjectContainer | undefined =>
  containers.find((container) => container.services.some((service) => service.kind === 'database' && service.id === databaseId));

// One project container, read from the caller's list. Polled while a service is still PROVISIONING, then left alone.
export function useProjectContainer(containerId: string) {
  const feature = useFeatureEnabled('projectcontainers');
  const query = useQuery({
    queryKey: containersKey,
    queryFn: listContainers,
    enabled: feature.enabled,
    refetchInterval: (current) => (isBuilding(current.state.data?.find((c) => c.id === containerId)) ? POLL_MS : false),
  });
  const container = query.data?.find((candidate) => candidate.id === containerId);
  return { ...query, container, featureOn: feature.enabled, featureLoading: feature.isLoading };
}

// Adds a database. The build outlasts the request: the answer is 202 with the database PROVISIONING and the
// owner password, once. The answer is dropped from the mutation cache as soon as nothing observes it.
export function useAddContainerDatabase(containerId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    gcTime: 0,
    mutationFn: async (settings: DatabaseSettings) =>
      (await api.post<WithPassword<DatabaseInstance>>(`/projects/${containerId}/databases`, settings, { headers: { Prefer: 'respond-async' } })).data,
    onSettled: () => queryClient.invalidateQueries({ queryKey: containersKey }),
  });
}

// The container that holds a database, read from the same list; none while the feature is off or the list is loading.
export function useContainerOfDatabase(databaseId: string, wanted = true) {
  const feature = useFeatureEnabled('projectcontainers');
  const query = useQuery({ queryKey: containersKey, queryFn: listContainers, enabled: wanted && feature.enabled && !!databaseId });
  return query.data ? containerOfDatabase(query.data, databaseId) : undefined;
}
