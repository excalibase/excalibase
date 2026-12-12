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

// A server site's variables are plain text; the route that reads them is for Developers and above.
function useSiteServices(projectId: string, enabled: boolean): readonly Service[] {
  const sites = useSites(projectId, enabled);
  const servers = enabled ? (sites.data ?? []).filter((site) => site.kind === 'server') : [];
  const envs = useQueries({ queries: servers.map((site) => ({ ...siteEnvQuery(projectId, site.id), enabled: enabled })) });
  return servers.flatMap((site, index) => {
    const vars = envs[index]?.data ?? {};
    const variables: EnvVar[] = Object.entries(vars).sort(([a], [b]) => a.localeCompare(b)).map(([name, value]) => ({ name, kind: 'literal', value }));
    return variables.length === 0 ? [] : [{ id: site.id, name: site.name, variables, editLink: siteEditLink(projectId, site) }];
  });
}

// The variables of every service in the project, in one place (studio_v2). Reading only: a value is
// changed in its service's own Variables tab, which is where the server takes the write.
export function ProjectVariablesPage() {
  useDocumentTitle('Variables');
  const { projectId = '' } = useParams<{ projectId: string }>();
  const { enabled: appHosting, isLoading: configLoading } = useAppHostingEnabled();
  const apps = useApps(projectId, appHosting);
  const { data, error } = apps;
  const isLoading = configLoading || apps.isLoading;
  const { canDevelop } = useProjectRole(projectId);
  const { enabled: sitesOffered } = useSitesEnabled();
  const { enabled: serverSitesOn } = useFeatureEnabled('sitesserver');
  const siteServices = useSiteServices(projectId, sitesOffered && serverSitesOn && canDevelop);
  const appServices: Service[] = (data ?? [])
    .filter((app) => app.env.length > 0)
    .map((app) => ({ id: app.id, name: app.name, variables: app.env, editLink: canDevelop ? editLink(projectId, app) : undefined }));
  const services = [...appServices, ...siteServices];
  return (
    <div className="mx-auto max-w-4xl space-y-4" data-testid="project-variables">
      <div>
        <h1 className="text-xl font-semibold text-text-primary">Variables</h1>
        <p className="text-sm text-text-tertiary">What each service in this project runs with. Secrets stay hidden; plain values show to Developers and above.</p>
      </div>
      {isLoading && <Loader2 className="w-5 h-5 animate-spin text-text-tertiary" aria-label="Loading" />}
      {error && <p role="alert" className="text-sm text-red-400">{apiErrorMessage(error, 'Could not load the variables')}</p>}
      {!isLoading && !appHosting && !sitesOffered && (
        <p className="text-sm text-text-secondary" data-testid="variables-not-offered">App hosting is not offered on this install, so there are no services with variables.</p>
      )}
      {!isLoading && (appHosting || sitesOffered) && !error && services.length === 0 && (
        <p className="text-sm text-text-secondary">No services with variables yet.</p>
      )}
      {services.map((service) => <ServiceVariables key={service.id} service={service} />)}
    </div>
  );
}
