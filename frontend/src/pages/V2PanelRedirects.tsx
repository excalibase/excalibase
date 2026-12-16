import { Navigate, useLocation, useParams } from 'react-router-dom';
import { panelSearch } from '../components/services/v2/panelState';
import { addSearch, type AddKind } from '../components/services/v2/add/addModel';

const projectRoot = (projectId: string) => `/project/${encodeURIComponent(projectId)}`;

// The old URL of a database page opens that tab of the database panel.
export function DatabaseTabRoute({ tab, view }: { readonly tab: string; readonly view?: string }) {
  const { projectId = '', table = '' } = useParams();
  const location = useLocation();
  const search = panelSearch(new URLSearchParams(location.search), { kind: 'database' }, tab);
  if (view) search.set('view', view);
  if (view === 'api' && table) search.set('table', table);
  return <Navigate replace to={{ pathname: projectRoot(projectId), search: search.toString(), hash: location.hash }} />;
}

// The old create URL opens the Add service dialog over the services canvas.
export function AddServiceRoute({ kind }: { readonly kind: AddKind }) {
  const { projectId = '' } = useParams();
  const location = useLocation();
  const search = addSearch(new URLSearchParams(location.search), kind, 1).toString();
  return <Navigate replace to={{ pathname: projectRoot(projectId), search }} />;
}
