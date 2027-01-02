import { useQuery } from '@tanstack/react-query';
import { api } from './client';
import { useAppsOf, type App } from './apps';
import {
  containerOfDatabase,
  containersKey,
  useContainerOfDatabase,
  type ContainerService,
  type ProjectContainer,
} from './projectContainers';
import { useAppHostingEnabled } from '../hooks/useDeploymentMode';
import { useInstances } from '../hooks/useProvisioning';
import type { DatabaseInstance } from '../types';
import { databaseLabel } from '../components/containers/databaseLabel';
import type { LeavesAlone } from '../utils/deletionNotice';
import { isMySQLProject } from '../utils/engine';

// A database of a project, with the name apps bind to it by (EXC-946).
export interface ProjectDatabase {
  id: string;
  name: string;
  databaseName: string;
  status: string;
  // what the first database's apps write in a variable to read it; '' while it has no name
  ref: string;
  mysql: boolean;
}

// Two databases that have the same name inside their servers are told apart by these (EXC-1185).
export type SharedNames = Readonly<Record<string, { readonly name: string; readonly databaseName: string }>>;

// The same rule the server resolves a reference by: the database's name where that says which one, else its
// id. A shared name says the first database only to the first database's own apps.
export function referenceName(
  databases: readonly Pick<ProjectDatabase, 'id' | 'databaseName'>[],
  id: string,
  appsDatabase: string,
): string {
  const at = databases.findIndex((database) => database.id === id);
  const name = databases[at]?.databaseName ?? '';
  const shared = databases.some((database) => database.id !== id && database.databaseName === name);
  return name !== '' && shared && (at !== 0 || appsDatabase !== id) ? id : name;
}

const DATABASE = 'database';
const RESTORING = 'RESTORING';

export function databasesOf(
  services: readonly ContainerService[],
  instances: readonly DatabaseInstance[],
): ProjectDatabase[] {
  // A read replica is not a database of the project: the server leaves it out when it counts what stays.
  const isReplica = (id: string) =>
    instances.some((instance) => instance.projectId === id && instance.kind === 'READ_REPLICA');
  const databases = services
    .filter((service) => service.kind === DATABASE && !isReplica(service.id))
    .map((service) => ({
      id: service.id,
      name: service.name,
      status: service.status,
      databaseName:
        instances.find((instance) => instance.projectId === service.id)?.databaseName ?? '',
      mysql: isMySQLProject(instances.find((instance) => instance.projectId === service.id)),
    }));
  return databases.map((database) => ({
    ...database,
    ref: referenceName(databases, database.id, databases[0]?.id ?? ''),
  }));
}

// Whether an app reads this database, by the rule the server resolves a reference by (AppDatabases.Find): an id, a
// name only one database has, or a shared name that means the oldest database to that database's own apps. A shared
// name that says no certain one counts for each database it may mean: none of them is called unused.
export function readsDatabase(databases: readonly Pick<ProjectDatabase, 'id' | 'databaseName'>[], app: App, id: string): boolean {
  return app.env.some(({ kind, reference }) => {
    if (kind !== 'reference' || reference?.sourceKind !== DATABASE || reference.sourceName === '') return false;
    if (reference.sourceName === id) return true;
    const named = databases.filter((database) => database.databaseName === reference.sourceName);
    if (!named.some((database) => database.id === id)) return false;
    const oldest = databases[0];
    return named.length === 1 || named[0] !== oldest || oldest.id !== app.projectId || oldest.id === id;
  });
}

// The apps whose variables read the database, in the order the project lists them.
export const appsReading = (databases: readonly ProjectDatabase[], apps: readonly App[], id: string): string[] =>
  apps.filter((app) => readsDatabase(databases, app, id)).map((app) => app.name);

// Every app of a project. An app is filed under the database whose page it was added from, so each is asked; one that
// is being deleted lists none. One list that cannot be read makes the whole unread: half a list reads as "no app".
// A read replica holds no apps, and only the instances tell it from a database.
export function useProjectApps(services: readonly ContainerService[], instances: { readonly data?: readonly DatabaseInstance[]; readonly isError: boolean }, enabled: boolean) {
  const databases = services.filter((service) => service.kind === DATABASE && !isLeaving(service.status));
  const known = databases.length < 2 || instances.data !== undefined;
  const ids = databases.length < 2 ? databases : databasesOf(databases, instances.data ?? []);
  // The server answers nothing for a database that is being restored, and a restore that stopped stays so: it is not
  // asked. unread names the databases whose apps are not in the list, so nobody takes it for the whole.
  const readable = ids.filter(({ status }) => status !== RESTORING);
  const apps = useAppsOf(readable.map(({ id }) => id), enabled && known);
  return {
    data: known ? apps.data : undefined, isError: apps.isError || (!known && instances.isError),
    unread: ids.filter(({ id, status }) => status === RESTORING || apps.refused.includes(id)).map(({ name }) => name), refetch: apps.refetch,
  };
}

// A container's databases and the apps reading each; empty until the project is known.
export function useContainerDatabases(container: ProjectContainer | undefined) {
  const instances = useInstances(true);
  const apps = useProjectApps(container?.services ?? [], instances, true);
  if (!container)
    return { enabled: false, appsError: false, databases: [] as ProjectDatabase[], appsReading: () => undefined };
  const databases = databasesOf(container.services, instances.data ?? []);
  return {
    enabled: true,
    // The apps list could not be read (refused, or the project is not serving): the page says so, not "Reading".
    appsError: apps.isError || apps.unread.length > 0,
    databases,
    // undefined until the project's apps have been read
    appsReading: (id: string) => (apps.data ? appsReading(databases, apps.data, id) : undefined),
  };
}

// How the apps of one database refer to the databases of its project, when there are several.
export interface DatabaseChoices {
  readonly refs: string[];
  readonly shared: SharedNames;
  readonly own: string;
}

// A database as a person picks it: what is stored, what is read, and which variables it has.
export interface DatabaseOption {
  readonly ref: string;
  readonly label: string;
  readonly mysql: boolean;
}

// A database still being built is not offered: the server refuses a reference to it.
export function choicesOf(all: readonly ProjectDatabase[], databaseId: string): DatabaseChoices | undefined {
  const databases = all.filter((database) => database.databaseName);
  const shared: Record<string, { name: string; databaseName: string }> = {};
  const refs: string[] = [];
  for (const database of databases) {
    if (database.status === 'PROVISIONING') continue;
    const ref = referenceName(databases, database.id, databaseId);
    if (databases.some((other) => other.id !== database.id && other.databaseName === database.databaseName))
      shared[ref] = { name: database.name, databaseName: database.databaseName };
    refs.push(ref);
  }
  if (refs.length < 2) return undefined;
  return { refs, shared, own: referenceName(databases, databaseId, databaseId) };
}

export function useDatabaseChoicesOf(databaseId: string): DatabaseChoices | undefined {
  const container = useContainerOfDatabase(databaseId, true);
  const instances = useInstances(true);
  if (!container) return undefined;
  return choicesOf(databasesOf(container.services, instances.data ?? []), databaseId);
}

// The databases an app filed under databaseId can be pointed at, its own first. One database reads as it always did.
export function useDatabaseOptions(databaseId: string, own: Pick<DatabaseInstance, 'databaseName' | 'databaseType'> | undefined): readonly DatabaseOption[] {
  const container = useContainerOfDatabase(databaseId, true);
  const databases = databasesOf(container?.services ?? [], useInstances(true).data ?? []);
  const choices = choicesOf(databases, databaseId);
  // A database without a name yet is no choice, as on a project with one database.
  if (!choices?.own) return own?.databaseName ? [{ ref: own.databaseName, label: own.databaseName, mysql: isMySQLProject(own) }] : [];
  const mysql = (ref: string) => databases.some((database) => database.mysql && referenceName(databases, database.id, databaseId) === ref);
  // Another database that is being deleted is not offered; what an app already stores stays on its own form.
  const leaving = (ref: string) => databases.some((database) => isLeaving(database.status) && referenceName(databases, database.id, databaseId) === ref);
  return [choices.own, ...choices.refs.filter((ref) => ref !== choices.own && !leaving(ref))]
    .map((ref) => ({ ref, label: databaseLabel(ref, choices.shared), mysql: mysql(ref) }));
}

// A database seen among its project's: which one it is, which others stay beside it, and which apps read it.
export interface DatabaseSiblings {
  readonly container: ProjectContainer;
  readonly self: ProjectDatabase;
  // the databases that stay: not scheduled for deletion and not being deleted
  readonly others: readonly ProjectDatabase[];
  // scheduled for deletion too, and not started: each can still be taken back
  readonly waiting: readonly ProjectDatabase[];
  readonly readers: readonly string[];
  // databases whose own apps could not be listed: being restored, or not this person's to read
  readonly unread: readonly string[];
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
  unread: readonly string[] = [],
): DatabaseSiblings | undefined {
  const self = databases.find((database) => database.id === databaseId);
  if (!self) return undefined;
  return {
    container,
    self,
    others: databases.filter(
      (database) => database.id !== databaseId && !isLeaving(database.status),
    ),
    waiting: databases.filter((database) => database.id !== databaseId && database.status === 'PENDING_DELETION'),
    readers,
    unread,
    otherServices: container.services.filter((service) => service.kind !== DATABASE).length,
  };
}

// 'off': the project is in no container, so the delete is what it always was.
// 'loading' and 'error': the project's databases are not known yet, so nothing may be confirmed.
export type SiblingsState =
  | { readonly state: 'off' }
  | { readonly state: 'loading' }
  | { readonly state: 'error'; readonly retry: () => void }
  | { readonly state: 'ready'; readonly siblings: DatabaseSiblings };

// The database among its project's, read afresh each time `open` turns true: a list kept from a minute ago may
// not know a sibling is going. Waits for the list.
export function useDatabaseSiblings(databaseId: string, open: boolean): SiblingsState {
  const instances = useInstances(open);
  const list = useQuery({
    queryKey: containersKey,
    queryFn: async () => (await api.get<ProjectContainer[]>('/projects')).data,
    enabled: open,
    staleTime: 0,
    refetchOnMount: 'always',
  });
  const container = list.data ? containerOfDatabase(list.data, databaseId) : undefined;
  // Apps are read only where the server hosts them; where it does not, no app reads the database.
  const hosting = useAppHostingEnabled();
  const apps = useProjectApps(container?.services ?? [], instances, open && hosting.enabled);
  if (hosting.isLoading) return { state: 'loading' };
  const retry = () => {
    void list.refetch();
    if (instances.isError) void instances.refetch();
    if (apps.isError) apps.refetch();
  };
  if (list.isError || instances.isError || apps.isError) return { state: 'error', retry };
  if (!list.data || list.isFetching) return { state: 'loading' };
  if (!container) return { state: 'off' };
  // The delete says which apps read the database and what its name is: both lists must be in.
  if (!instances.data || (hosting.enabled && !apps.data))
    return { state: 'loading' };
  const databases = databasesOf(container.services, instances.data);
  const self = databases.find((database) => database.id === databaseId);
  const readers = self && apps.data ? appsReading(databases, apps.data, self.id) : [];
  const siblings = siblingsOf(container, databases, databaseId, readers, apps.unread);
  return siblings ? { state: 'ready', siblings } : { state: 'off' };
}

// A database whose project does not go with it, for the words in utils/deletionNotice.ts; undefined where the whole
// project goes, or nothing is known.
export function useLeavesAlone(databaseId: string): LeavesAlone | undefined {
  const siblings = useKnownSiblings(databaseId);
  if (!siblings || siblings.others.length + siblings.waiting.length === 0) return undefined;
  return { name: siblings.self.name, othersStay: siblings.others.length > 0 };
}

// The same, read from the list as it stands, for a label that is only shown: none while the list is loading.
export function useKnownSiblings(databaseId: string): DatabaseSiblings | undefined {
  const container = useContainerOfDatabase(databaseId, true);
  const usage = useContainerDatabases(container);
  if (!container) return undefined;
  const self = usage.databases.find((database) => database.id === databaseId);
  return siblingsOf(
    container,
    usage.databases,
    databaseId,
    self ? (usage.appsReading(self.id) ?? []) : [],
  );
}
