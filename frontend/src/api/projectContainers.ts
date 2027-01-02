import { useMutation, useQuery, useQueryClient, type QueryClient, type QueryKey } from '@tanstack/react-query';
import { api } from './client';
import type { DatabaseInstance, DatabaseSettings, WithPassword } from '../types';

// What GET /projects answers per project container (EXC-943), and what its services are.
export interface ContainerService {
  kind: string;
  id: string;
  name: string;
  status: string;
  // A running database that is down or cannot be read (EXC-1202).
  databaseState?: 'DOWN' | 'UNKNOWN';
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
  createdAt: string;
  services: ContainerService[];
  addFailure?: ContainerAddFailure;
}

export const PROVISIONING = 'PROVISIONING';
const POLL_MS = 3000;
// Under the database list's key: whatever makes that one stale (a create, a delete, a cancelled deletion, a
// restore into a new project) makes this one stale too. The plan count reads it.
export const containersKey = ['instances', 'containers'] as const;

export const isBuilding = (container: ProjectContainer | undefined): boolean =>
  container?.services.some((service) => service.status === PROVISIONING) ?? false;

// A deleted thing leaves a list the page holds: an answer from before the deletion is dropped, then the list is read again.
export async function takeOut<T>(qc: QueryClient, queryKey: QueryKey, without: (held: T) => T): Promise<void> {
  await qc.cancelQueries({ queryKey, exact: true });
  qc.setQueryData<T>(queryKey, (held) => (held === undefined ? held : without(held)));
  await qc.invalidateQueries({ queryKey, exact: true });
}

export const takeOutOfProject = (qc: QueryClient, kind: string, id: string): Promise<void> =>
  takeOut<ProjectContainer[]>(qc, containersKey, (held) =>
    held.map((c) => ({ ...c, services: c.services.filter((s) => s.kind !== kind || s.id !== id) })));

const listContainers = async () => (await api.get<ProjectContainer[]>('/projects')).data;

// The caller's project containers.
export function useProjectContainers() {
  const query = useQuery({ queryKey: containersKey, queryFn: listContainers });
  return { containers: query.data ?? [], loaded: query.data !== undefined, error: query.error, refetch: query.refetch };
}

// One organization's project containers; undefined while the list is unread.
export function useOrgContainers(orgId: string | undefined): ProjectContainer[] | undefined {
  const { containers, loaded } = useProjectContainers();
  return loaded ? containers.filter((c) => c.orgId === orgId) : undefined;
}

// The container whose services hold this database, if any.
export const containerOfDatabase = (containers: readonly ProjectContainer[], databaseId: string): ProjectContainer | undefined =>
  containers.find((container) => container.services.some((service) => service.kind === 'database' && service.id === databaseId));

// One project container, read from the caller's list. Polled while a service is still PROVISIONING, then left alone.
export function useProjectContainer(containerId: string) {
  const query = useQuery({
    queryKey: containersKey,
    queryFn: listContainers,
    refetchInterval: (current) => (isBuilding(current.state.data?.find((c) => c.id === containerId)) ? POLL_MS : false),
  });
  const container = query.data?.find((candidate) => candidate.id === containerId);
  return { ...query, container };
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

// The container that holds a database, read from the same list; none while the list is loading.
export function useContainerOfDatabase(databaseId: string, wanted = true) {
  const query = useQuery({ queryKey: containersKey, queryFn: listContainers, enabled: wanted && !!databaseId });
  return query.data ? containerOfDatabase(query.data, databaseId) : undefined;
}
