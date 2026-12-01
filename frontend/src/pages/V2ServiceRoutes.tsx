import { lazy, Suspense } from 'react';
import { Navigate, useParams } from 'react-router-dom';
import { useStudioV2Settling } from '../hooks/useDeploymentMode';
import { panelSearch, parseServiceKey, serviceKey, type ServiceKind } from '../components/services/v2/panelState';

const ContainerDetailPage = lazy(() => import('./ContainerDetailPage').then((m) => ({ default: m.ContainerDetailPage })));
const SiteDetailPage = lazy(() => import('./SiteDetailPage').then((m) => ({ default: m.SiteDetailPage })));

// With studio_v2 on, an app's or a site's own URL (a bookmark, an old link) opens its panel on the
// services view; with it off the v1 page stays. An id the panel cannot name opens the view with no panel.
function ServiceDetailRoute({ kind, param, V1 }: { readonly kind: ServiceKind; readonly param: string; readonly V1: React.ComponentType }) {
  const { projectId = '', ...params } = useParams();
  const { enabled, loading } = useStudioV2Settling();
  if (loading) return null;
  if (!enabled) return <Suspense fallback={null}><V1 /></Suspense>;
  const ref = parseServiceKey(serviceKey({ kind, id: params[param] }));
  const search = ref ? panelSearch(new URLSearchParams(), ref).toString() : '';
  return <Navigate replace to={{ pathname: `/project/${projectId}`, search }} />;
}

export function AppDetailRoute() {
  return <ServiceDetailRoute kind="app" param="appId" V1={ContainerDetailPage} />;
}

export function SiteDetailRoute() {
  return <ServiceDetailRoute kind="site" param="siteId" V1={SiteDetailPage} />;
}
