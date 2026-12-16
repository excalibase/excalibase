import { lazy, Suspense } from 'react';
import { Navigate, useLocation, useParams } from 'react-router-dom';
import { useStudioV2Settling } from '../hooks/useDeploymentMode';
import { flagged } from './flagged';
import { panelSearch, parseServiceKey, serviceKey, type ServiceKind } from '../components/services/v2/panelState';

const ContainerDetailPage = lazy(() => import('./ContainerDetailPage').then((m) => ({ default: m.ContainerDetailPage })));
const EdgeFunctionsPage = lazy(() => import('./EdgeFunctionsPage').then((m) => ({ default: m.EdgeFunctionsPage })));
const DeployFunctionV2 = lazy(() => import('../components/functions/v2/DeployFunctionV2').then((m) => ({ default: m.DeployFunctionV2 })));
const SiteDetailPage = lazy(() => import('./SiteDetailPage').then((m) => ({ default: m.SiteDetailPage })));

// With studio_v2 on, an app's or a site's own URL (a bookmark, an old link) opens its panel on the
// services view, keeping the link's ?tab= and #fragment; with it off the v1 page stays. An id the panel cannot name
// opens the view with no panel.
function ServiceDetailRoute({ kind, param, V1 }: { readonly kind: ServiceKind; readonly param: string; readonly V1: React.ComponentType }) {
  const { projectId = '', ...params } = useParams();
  const location = useLocation();
  const { enabled, loading } = useStudioV2Settling();
  if (loading) return null;
  if (!enabled) return <Suspense fallback={null}><V1 /></Suspense>;
  const ref = parseServiceKey(serviceKey({ kind, id: params[param] }));
  // The link's own ?tab= and #fragment go along, so a link to the Deploys tab still opens it.
  const incoming = new URLSearchParams(location.search);
  const search = ref ? panelSearch(incoming, ref, incoming.get('tab') ?? undefined).toString() : '';
  return <Navigate replace to={{ pathname: `/project/${encodeURIComponent(projectId)}`, search, hash: location.hash }} />;
}

export function AppDetailRoute() {
  return <ServiceDetailRoute kind="app" param="appId" V1={ContainerDetailPage} />;
}

export function SiteDetailRoute() {
  return <ServiceDetailRoute kind="site" param="siteId" V1={SiteDetailPage} />;
}

// The deploy page of the functions service: with studio_v2 the canvas's form, with it off the v1 page.
export const EdgeFunctionsRoute = flagged(EdgeFunctionsPage, DeployFunctionV2);
