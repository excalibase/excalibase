import { lazy } from 'react';
import { Navigate, useLocation, useParams } from 'react-router-dom';
import { panelSearch, parseServiceKey, serviceKey, type ServiceKind } from '../components/services/v2/panelState';

// An app's or a site's own URL (a bookmark, an old link) opens its panel on the services view, keeping the link's
// ?tab= and #fragment. An id the panel cannot name opens the view with no panel.
function ServiceDetailRoute({ kind, param }: { readonly kind: ServiceKind; readonly param: string }) {
  const { projectId = '', ...params } = useParams();
  const location = useLocation();
  const ref = parseServiceKey(serviceKey({ kind, id: params[param] }));
  // The link's own ?tab= and #fragment go along, so a link to the Deploys tab still opens it.
  const incoming = new URLSearchParams(location.search);
  const search = ref ? panelSearch(incoming, ref, incoming.get('tab') ?? undefined).toString() : '';
  return <Navigate replace to={{ pathname: `/project/${encodeURIComponent(projectId)}`, search, hash: location.hash }} />;
}

export function AppDetailRoute() {
  return <ServiceDetailRoute kind="app" param="appId" />;
}

export function SiteDetailRoute() {
  return <ServiceDetailRoute kind="site" param="siteId" />;
}

// The deploy page of the functions service.
export const EdgeFunctionsRoute = lazy(() => import('../components/functions/v2/DeployFunctionV2').then((m) => ({ default: m.DeployFunctionV2 })));
