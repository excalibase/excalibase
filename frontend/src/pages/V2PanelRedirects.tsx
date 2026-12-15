import { Suspense } from 'react';
import { Navigate, useLocation, useParams } from 'react-router-dom';
import { useStudioV2Settling } from '../hooks/useDeploymentMode';
import { panelSearch } from '../components/services/v2/panelState';

const projectRoot = (projectId: string) => `/project/${encodeURIComponent(projectId)}`;

// With studio_v2 on, the old URL of a database page opens that tab of the database panel; with it off the v1 page stays.
export function DatabaseTabRoute({ tab, V1 }: { readonly tab: string; readonly V1: React.ComponentType }) {
  const { projectId = '' } = useParams();
  const location = useLocation();
  const { enabled, loading } = useStudioV2Settling();
  if (loading) return null;
  if (!enabled) return <Suspense fallback={null}><V1 /></Suspense>;
  const search = panelSearch(new URLSearchParams(location.search), { kind: 'database' }, tab).toString();
  return <Navigate replace to={{ pathname: projectRoot(projectId), search, hash: location.hash }} />;
}
