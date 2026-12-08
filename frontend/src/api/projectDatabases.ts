import { useQuery } from '@tanstack/react-query';
import { api } from './client';
import { useApps, type App } from './apps';
import {
  containerOfDatabase,
  useContainerOfDatabase,
  type ContainerService,
  type ProjectContainer,
} from './projectContainers';
import { useAppHostingEnabled, useFeatureEnabled } from '../hooks/useDeploymentMode';
import { useInstances } from '../hooks/useProvisioning';
import type { DatabaseInstance } from '../types';

// A database of a project, with the name apps bind to it by (EXC-946).
export interface ProjectDatabase {
  id: string;
  name: string;
  databaseName: string;
  status: string;
}

const DATABASE = 'database';

export function databasesOf(
  services: readonly ContainerService[],
  instances: readonly DatabaseInstance[],
): ProjectDatabase[] {
  // A read replica is not a database of the project: the server leaves it out when it counts what stays.
  const isReplica = (id: string) =>
    instances.some((instance) => instance.projectId === id && instance.kind === 'READ_REPLICA');
  return services
    .filter((service) => service.kind === DATABASE && !isReplica(service.id))
    .map((service) => ({
      id: service.id,
      name: service.name,
      status: service.status,
      databaseName:
        instances.find((instance) => instance.projectId === service.id)?.databaseName ?? '',
    }));
}

// The apps whose variables read the database called databaseName, in the order the project lists them.
export const appsReading = (apps: readonly App[], databaseName: string): string[] =>
  databaseName === ''
    ? []
    : apps
        .filter((app) =>
          app.env.some(
            (variable) =>
              variable.kind === 'reference' && variable.reference?.sourceName === databaseName,
          ),
        )
        .map((app) => app.name);

// A container's databases and the apps reading each; empty, and nothing asked of the server, while the flag is off.
export function useContainerDatabases(container: ProjectContainer | undefined) {
  const { enabled } = useFeatureEnabled('multidatabase');
  const instances = useInstances(enabled);
  const apps = useApps(
    container?.services.find((service) => service.kind === DATABASE)?.id ?? '',
    enabled,
  );
  if (!enabled || !container)
    return { enabled: false, databases: [] as ProjectDatabase[], appsReading: () => undefined };
  return {
    enabled,
    databases: databasesOf(container.services, instances.data ?? []),
    // undefined until the project's apps have been read
    appsReading: (databaseName: string) =>
      apps.data ? appsReading(apps.data, databaseName) : undefined,
  };
}

// The names of the databases of the project a database belongs to, when the flag is on and there are several.
export function useDatabaseNamesOf(databaseId: string): string[] | undefined {
  const { enabled } = useFeatureEnabled('multidatabase');
  const container = useContainerOfDatabase(databaseId, enabled);
  const instances = useInstances(enabled);
  if (!enabled || !container) return undefined;
  const names = databasesOf(container.services, instances.data ?? [])
    .map((database) => database.databaseName)
    .filter(Boolean);
  return names.length > 1 ? names : undefined;
}

// A database seen among its project's: which one it is, which others stay beside it, and which apps read it.
export interface DatabaseSiblings {
  readonly container: ProjectContainer;
  readonly self: ProjectDatabase;
  // the databases that stay: not scheduled for deletion and not being deleted
  readonly others: readonly ProjectDatabase[];
  readonly readers: readonly string[];
  // services of the project that are not databases: apps and sites
  readonly otherServices: number;
}

// What the server counts as leaving: a database in one of these does not stay (EXC-946).
const LEAVING = new Set(['PENDING_DELETION', 'DELETING', 'BACKUPS_PENDING_DELETE', 'DELETED']);
export const isLeaving = (status: string): boolean => LEAVING.has(status);

export function siblingsOf(
  container: ProjectContainer,
  databases: readonly ProjectDatabase[],
  databaseId: string,
  readers: readonly string[],
): DatabaseSiblings | undefined {
  const self = databases.find((database) => database.id === databaseId);
  if (!self) return undefined;
  return {
    container,
    self,
    others: databases.filter(
      (database) => database.id !== databaseId && !isLeaving(database.status),
    ),
    readers,
    otherServices: container.services.filter((service) => service.kind !== DATABASE).length,
  };
}

// 'off': the flag is off or the project is in no container, so the delete is what it always was.
// 'loading' and 'error': the project's databases are not known yet, so nothing may be confirmed.
export type SiblingsState =
  | { readonly state: 'off' }
  | { readonly state: 'loading' }
  | { readonly state: 'error'; readonly retry: () => void }
  | { readonly state: 'ready'; readonly siblings: DatabaseSiblings };

// The database among its project's, read afresh each time `open` turns true: a list kept from a minute ago may
// not know a sibling is going. Waits for the flag, and for the list.
export function useDatabaseSiblings(databaseId: string, open: boolean): SiblingsState {
  const flag = useFeatureEnabled('multidatabase');
  const containers = useFeatureEnabled('projectcontainers');
  const instances = useInstances(flag.enabled && open);
  const list = useQuery({
    queryKey: ['project-containers'],
    queryFn: async () => (await api.get<ProjectContainer[]>('/projects')).data,
    enabled: open && flag.enabled && containers.enabled,
    staleTime: 0,
    refetchOnMount: 'always',
  });
  const container = list.data ? containerOfDatabase(list.data, databaseId) : undefined;
  // Apps are read only where the server hosts them; where it does not, no app reads the database.
  const hosting = useAppHostingEnabled();
  // The server lists no apps of a project that is being deleted, so they are read from a database that is not.
  const appsProject =
    container?.services.find((service) => service.kind === DATABASE && !isLeaving(service.status))
      ?.id ?? '';
  const apps = useApps(appsProject, flag.enabled && open && hosting.enabled);
  if (flag.isLoading || containers.isLoading || hosting.isLoading) return { state: 'loading' };
  if (!flag.enabled || !containers.enabled) return { state: 'off' };
  const retry = () => {
    void list.refetch();
    if (instances.isError) void instances.refetch();
    if (apps.isError) void apps.refetch();
  };
  if (list.isError || instances.isError || apps.isError) return { state: 'error', retry };
  if (!list.data || list.isFetching) return { state: 'loading' };
  if (!container) return { state: 'off' };
  // The delete says which apps read the database and what its name is: both lists must be in.
  if (!instances.data || (hosting.enabled && appsProject !== '' && !apps.data))
    return { state: 'loading' };
  const databases = databasesOf(container.services, instances.data);
  const self = databases.find((database) => database.id === databaseId);
  const readers = self && apps.data ? appsReading(apps.data, self.databaseName) : [];
  const siblings = siblingsOf(container, databases, databaseId, readers);
  return siblings ? { state: 'ready', siblings } : { state: 'off' };
}

// The same, read from the list as it stands, for a label that is only shown: none while the flag is off or the list is loading.
export function useKnownSiblings(databaseId: string): DatabaseSiblings | undefined {
  const { enabled } = useFeatureEnabled('multidatabase');
  const container = useContainerOfDatabase(databaseId, enabled);
  const usage = useContainerDatabases(container);
  if (!enabled || !container) return undefined;
  const self = usage.databases.find((database) => database.id === databaseId);
  return siblingsOf(
    container,
    usage.databases,
    databaseId,
    self ? (usage.appsReading(self.databaseName) ?? []) : [],
  );
}
