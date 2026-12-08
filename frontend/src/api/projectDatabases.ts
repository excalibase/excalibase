import { useApps, type App } from './apps';
import { useContainerOfDatabase, type ContainerService, type ProjectContainer } from './projectContainers';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';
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

export function databasesOf(services: readonly ContainerService[], instances: readonly DatabaseInstance[]): ProjectDatabase[] {
  return services
    .filter((service) => service.kind === DATABASE)
    .map((service) => ({
      id: service.id,
      name: service.name,
      status: service.status,
      databaseName: instances.find((instance) => instance.projectId === service.id)?.databaseName ?? '',
    }));
}

// The apps whose variables read the database called databaseName, in the order the project lists them.
export const appsReading = (apps: readonly App[], databaseName: string): string[] =>
  databaseName === ''
    ? []
    : apps
        .filter((app) => app.env.some((variable) => variable.kind === 'reference' && variable.reference?.sourceName === databaseName))
        .map((app) => app.name);

// A container's databases and the apps reading each; empty, and nothing asked of the server, while the flag is off.
export function useContainerDatabases(container: ProjectContainer | undefined) {
  const { enabled } = useFeatureEnabled('multidatabase');
  const instances = useInstances(enabled);
  const apps = useApps(container?.services.find((service) => service.kind === DATABASE)?.id ?? '', enabled);
  if (!enabled || !container) return { enabled: false, databases: [] as ProjectDatabase[], appsReading: () => undefined };
  return {
    enabled,
    databases: databasesOf(container.services, instances.data ?? []),
    // undefined until the project's apps have been read
    appsReading: (databaseName: string) => (apps.data ? appsReading(apps.data, databaseName) : undefined),
  };
}

// The names of the databases of the project a database belongs to, when the flag is on and there are several.
export function useDatabaseNamesOf(databaseId: string): string[] | undefined {
  const { enabled } = useFeatureEnabled('multidatabase');
  const container = useContainerOfDatabase(databaseId, enabled);
  const instances = useInstances(enabled);
  if (!enabled || !container) return undefined;
  const names = databasesOf(container.services, instances.data ?? []).map((database) => database.databaseName).filter(Boolean);
  return names.length > 1 ? names : undefined;
}

// A database seen among its project's: which one it is, which others stay beside it, and which apps read it.
// Undefined while the flag is off, the list is loading, or the database is in no project.
export interface DatabaseSiblings {
  readonly container: ProjectContainer;
  readonly self: ProjectDatabase;
  readonly others: readonly ProjectDatabase[];
  readonly readers: readonly string[];
  // services of the project that are not databases: apps and sites
  readonly otherServices: number;
}

export function useDatabaseSiblings(databaseId: string): DatabaseSiblings | undefined {
  const { enabled } = useFeatureEnabled('multidatabase');
  const container = useContainerOfDatabase(databaseId, enabled);
  const usage = useContainerDatabases(container);
  if (!enabled || !container) return undefined;
  const self = usage.databases.find((database) => database.id === databaseId);
  if (!self) return undefined;
  return {
    container,
    self,
    others: usage.databases.filter((database) => database.id !== databaseId),
    readers: usage.appsReading(self.databaseName) ?? [],
    otherServices: container.services.filter((service) => service.kind !== DATABASE).length,
  };
}
