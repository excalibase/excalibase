import { Link, useParams } from 'react-router-dom';
import { useQueries } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { apiErrorMessage, useApps, type App, type EnvVar } from '../api/apps';
import { siteEnvQuery } from '../api/siteServer';
import { useSites, type Site } from '../api/sites';
import { VariableRow } from '../components/variables/VariableRow';
import { panelSearch } from '../components/services/v2/panelState';
import { useAppHostingEnabled, useFeatureEnabled, useSitesEnabled } from '../hooks/useDeploymentMode';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { useProjectRole } from '../hooks/useProjectRole';
import { PAGE_CONTAINER_CLASS, PAGE_TITLE_CLASS } from '../components/ui/v2/pageStyles';

function editLink(projectId: string, app: App): string {
  return `/project/${projectId}?${panelSearch(new URLSearchParams(), { kind: 'app', id: app.id }, 'variables').toString()}`;
}

function siteEditLink(projectId: string, site: Site): string {
  return `/project/${projectId}?${panelSearch(new URLSearchParams(), { kind: 'site', id: site.id }, 'variables').toString()}`;
}

interface Service {
  readonly id: string;
  readonly name: string;
  readonly variables: readonly EnvVar[];
  readonly editLink?: string;
}

function ServiceVariables({ service }: { readonly service: Service }) {
  return (
    <section aria-label={service.name} className="space-y-2">
      <div className="flex items-center justify-between gap-3">
        <h2 className="text-[15px] font-semibold text-text-primary">{service.name}</h2>
        {service.editLink && (
          <Link to={service.editLink} aria-label={`Edit variables of ${service.name}`} className="text-sm text-purple-400 hover:underline">
            Edit variables
          </Link>
        )}
      </div>
      <ul className="divide-y divide-border-primary rounded-lg border border-border-primary bg-surface-card">
        {service.variables.map((variable) => <VariableRow key={variable.name} variable={variable} />)}
      </ul>
    </section>
  );
}

interface SiteServices {
  readonly services: readonly Service[];
  readonly isLoading: boolean;
  readonly listError: unknown;
  readonly failed: readonly { readonly site: Site; readonly error: unknown; readonly retry: () => void }[];
}

// A server site's variables are plain text; the route that reads them is for Developers and above.
function useSiteServices(projectId: string, enabled: boolean): SiteServices {
  const sites = useSites(projectId, enabled);
  const servers = enabled ? (sites.data ?? []).filter((site) => site.kind === 'server') : [];
  const envs = useQueries({ queries: servers.map((site) => ({ ...siteEnvQuery(projectId, site.id), enabled })) });
  const services: Service[] = [];
  const failed: SiteServices['failed'][number][] = [];
  servers.forEach((site, index) => {
    const env = envs[index];
    if (env?.error) {
      failed.push({ site, error: env.error, retry: () => void env.refetch() });
      return;
    }
    const variables: EnvVar[] = Object.entries(env?.data ?? {}).sort(([a], [b]) => a.localeCompare(b)).map(([name, value]) => ({ name, kind: 'literal', value }));
    if (variables.length > 0) services.push({ id: site.id, name: site.name, variables, editLink: siteEditLink(projectId, site) });
  });
  const isLoading = enabled && (sites.isLoading || envs.some((env) => env.isLoading));
  return { services, isLoading, listError: sites.error, failed };
}

// The variables of every service in the project, in one place (studio_v2). Reading only: a value is
// changed in its service's own Variables tab, which is where the server takes the write.
export function ProjectVariablesPage() {
  useDocumentTitle('Variables');
  const { projectId = '' } = useParams<{ projectId: string }>();
  const { enabled: appHosting, isLoading: configLoading } = useAppHostingEnabled();
  const apps = useApps(projectId, appHosting);
  const { data, error } = apps;
  const role = useProjectRole(projectId);
  const { canDevelop } = role;
  const { enabled: sitesOffered } = useSitesEnabled();
  const { enabled: serverSitesOn } = useFeatureEnabled('sitesserver');
  const sitesWanted = sitesOffered && serverSitesOn;
  const sitesState = useSiteServices(projectId, sitesWanted && canDevelop);
  // Site variables wait on the caller's role, so its lookup counts as loading and its failure as an error.
  const roleFailed = sitesWanted && role.failed;
  const isLoading = configLoading || apps.isLoading || sitesState.isLoading || (sitesWanted && role.isLoading);
  const loadError = error ?? sitesState.listError;
  const hasProblem = !!loadError || roleFailed || sitesState.failed.length > 0;
  const appServices: Service[] = (data ?? [])
    .filter((app) => app.env.length > 0)
    .map((app) => ({ id: app.id, name: app.name, variables: app.env, editLink: canDevelop ? editLink(projectId, app) : undefined }));
  const services = [...appServices, ...sitesState.services];
  return (
    <div className={PAGE_CONTAINER_CLASS} data-testid="project-variables">
      <div>
        <h1 className={PAGE_TITLE_CLASS}>Variables</h1>
        <p className="text-sm text-text-tertiary">What each service in this project runs with. Secrets stay hidden; plain values show to Developers and above.</p>
      </div>
      {isLoading && <Loader2 className="w-5 h-5 animate-spin text-text-tertiary" aria-label="Loading" />}
      {loadError ? <p role="alert" className="text-sm text-red-400">{apiErrorMessage(loadError, 'Could not load the variables')}</p> : null}
      {roleFailed && <p role="alert" className="text-sm text-red-400">Could not check your role in this project, so site variables are not shown.</p>}
      {sitesState.failed.map(({ site, error: siteError, retry }) => (
        <p key={site.id} role="alert" className="flex items-center gap-3 text-sm text-red-400">
          <span>{apiErrorMessage(siteError, `Could not load the variables of ${site.name}`)} ({site.name})</span>
          <button type="button" onClick={retry} className="text-purple-400 hover:underline">Retry</button>
        </p>
      ))}
      {!isLoading && !appHosting && !sitesOffered && (
        <p className="text-sm text-text-secondary" data-testid="variables-not-offered">App hosting is not offered on this install, so there are no services with variables.</p>
      )}
      {!isLoading && (appHosting || sitesOffered) && !hasProblem && services.length === 0 && (
        <p className="text-sm text-text-secondary">No services with variables yet.</p>
      )}
      {services.map((service) => <ServiceVariables key={service.id} service={service} />)}
    </div>
  );
}
