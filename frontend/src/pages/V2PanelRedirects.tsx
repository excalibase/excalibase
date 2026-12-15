import { Suspense } from 'react';
import { Navigate, useLocation, useParams } from 'react-router-dom';
import { useStudioV2Settling } from '../hooks/useDeploymentMode';
import { panelSearch } from '../components/services/v2/panelState';
import { addSearch, type AddKind } from '../components/services/v2/add/addModel';

const projectRoot = (projectId: string) => `/project/${encodeURIComponent(projectId)}`;

// With studio_v2 on, the old URL of a database page opens that tab of the database panel; with it off the v1 page stays.
export function DatabaseTabRoute({ tab, view, V1 }: { readonly tab: string; readonly view?: 'sql' | 'schema' | 'api'; readonly V1: React.ComponentType }) {
  const { projectId = '', table = '' } = useParams();
  const location = useLocation();
  const { enabled, loading } = useStudioV2Settling();
  if (loading) return null;
  if (!enabled) return <Suspense fallback={null}><V1 /></Suspense>;
  const search = panelSearch(new URLSearchParams(location.search), { kind: 'database' }, tab);
  if (view) search.set('view', view);
  if (view === 'api' && table) search.set('table', table);
  return <Navigate replace to={{ pathname: projectRoot(projectId), search: search.toString(), hash: location.hash }} />;
}

// With studio_v2 on, the old create URL opens the Add service dialog over the services canvas; with it off the v1 page stays.
export function AddServiceRoute({ kind, V1 }: { readonly kind: AddKind; readonly V1: React.ComponentType }) {
  const { projectId = '' } = useParams();
  const location = useLocation();
  const { enabled, loading } = useStudioV2Settling();
  if (loading) return null;
  if (!enabled) return <Suspense fallback={null}><V1 /></Suspense>;
  const search = addSearch(new URLSearchParams(location.search), kind, 1).toString();
  return <Navigate replace to={{ pathname: projectRoot(projectId), search }} />;
}
