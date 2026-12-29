import { useAppHostingEnabled, useFunctionsOffered, useSitesEnabled, useStorageOffered } from '../../../hooks/useDeploymentMode';
import { useInstance } from '../../../hooks/useProvisioning';
import { useApps, type App } from '../../../api/apps';
import { useSites, type Site } from '../../../api/sites';
import { useBuckets, type Bucket } from '../../../hooks/useStorage';
import { isNotOffered } from '../../../utils/notOffered';
import { isAddingDatabase } from '../../../utils/engine';
import { useEdgeFunctions } from '../../../hooks/useEdgeFunctions';
import type { DatabaseInstance } from '../../../types';
import type { EdgeFunction } from '../../../types/edgefn';
import type { ServiceRef } from './panelState';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { useContainerOfDatabase } from '../../../api/projectContainers';

export interface ProjectServices {
  // The project record, whether or not it has a database.
  readonly project?: DatabaseInstance;
  // Present only when the project has a database; a container-only project has none.
  readonly database?: DatabaseInstance;
  readonly apps: readonly App[];
  readonly sites: readonly Site[];
  readonly buckets: readonly Bucket[];
  readonly functions: readonly EdgeFunction[];
  readonly appHosting: boolean;
  readonly sitesOn: boolean;
  // False when the install does not mount storage: its list answers 404.
  readonly storageOffered: boolean;
  // False when the install does not mount edge functions: its list answers 404.
  readonly functionsOffered: boolean;
  // A project waiting to be deleted refuses the list, so there is no count to show.
  readonly functionsUnlisted?: boolean;
  // What this caller may add: an app, site, function or bucket needs Developer, a database Admin.
  readonly canDevelop: boolean;
  readonly canAdmin: boolean;
  // The project that holds the database, where one more can be added; read for an admin only.
  readonly containerId?: string;
  readonly loading: boolean;
  readonly error: unknown;
}

// Everything a project holds, from the same hooks the single-service pages use.
// A service the install does not offer is never asked for. Edge Functions are
// A request that failed is reported in `error`, never read as "none"; an install
// without the functions runtime answers 404, which is "not offered".
export function useProjectServices(projectId: string): ProjectServices {
  const { enabled: appHosting, isLoading: hostingLoading } = useAppHostingEnabled();
  const { enabled: sitesOn, isLoading: sitesConfigLoading } = useSitesEnabled();
  const instance = useInstance(projectId);
  const role = useProjectRole(projectId);
  const apps = useApps(projectId, appHosting);
  const sites = useSites(sitesOn ? projectId : '');
  // An install with no file storage says so in its config: its routes are not mounted, so they are not asked.
  const storage = useStorageOffered();
  const buckets = useBuckets(storage.offered && !storage.isLoading ? projectId : '');
  // An install with no function runtime says so in its config: its list is not asked for, so it cannot fail.
  const runtime = useFunctionsOffered();
  const functions = useEdgeFunctions(projectId, runtime.offered && !runtime.isLoading);
  const project = instance.data;
  const container = useContainerOfDatabase(projectId, role.canAdmin && project !== undefined && !project.noDatabase);
  const storageOffered = storage.offered && !isNotOffered(buckets.error);
  const functionsOffered = runtime.offered && !runtime.isLoading && !functions.isLoading && !isNotOffered(functions.error);

  return {
    project,
    database: project && !project.noDatabase ? project : undefined,
    apps: appHosting ? (apps.data ?? []) : [],
    sites: sitesOn ? (sites.data ?? []) : [],
    buckets: Array.isArray(buckets.data) ? buckets.data : [],
    functions: Array.isArray(functions.data) ? functions.data : [],
    appHosting,
    sitesOn,
    storageOffered,
    functionsOffered,
    functionsUnlisted: project?.status === 'PENDING_DELETION' && functions.data === undefined,
    canDevelop: role.canDevelop,
    canAdmin: role.canAdmin,
    containerId: container?.id,
    loading: role.isLoading || hostingLoading || sitesConfigLoading || storage.isLoading || instance.isLoading || apps.isLoading || sites.isLoading || buckets.isLoading || functions.isLoading,
    error: instance.error ?? apps.error ?? sites.error ?? (storageOffered ? buckets.error : undefined) ?? (isNotOffered(functions.error) ? undefined : functions.error),
  };
}

// Whether the project really holds the service a link names.
export function hasService(services: ProjectServices, ref: ServiceRef): boolean {
  switch (ref.kind) {
    case 'database':
      return services.database !== undefined;
    case 'app':
      return services.apps.some((app) => app.id === ref.id);
    case 'site':
      return services.sites.some((site) => site.id === ref.id);
    case 'storage':
      return services.buckets.some((bucket) => bucket.name === ref.id);
    case 'functions':
      return services.functionsOffered;
  }
}

export const isEmptyProject = (services: ProjectServices): boolean =>
  !services.loading &&
  services.error == null &&
  services.project !== undefined &&
  services.database === undefined &&
  !isAddingDatabase(services.project) &&
  services.apps.length === 0 &&
  services.sites.length === 0 &&
  services.buckets.length === 0 &&
  services.functions.length === 0;
