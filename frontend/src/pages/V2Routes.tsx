import { lazy, Suspense } from 'react';
import { useStudioV2 } from '../hooks/useDeploymentMode';

const SqlEditorPage = lazy(() => import('./SqlEditorPage').then((m) => ({ default: m.SqlEditorPage })));
const SchemaDesignerPage = lazy(() => import('./SchemaDesignerPage').then((m) => ({ default: m.SchemaDesignerPage })));
const SqlEditorV2 = lazy(() => import('../components/sql/v2/SqlEditorV2').then((m) => ({ default: m.SqlEditorV2 })));
const SchemaV2 = lazy(() => import('../components/schema/v2/SchemaV2').then((m) => ({ default: m.SchemaV2 })));

// A page with a Studio v2 version: the flag picks which one the route shows.
export function SqlEditorRoute() {
  const { enabled } = useStudioV2();
  return <Suspense fallback={null}>{enabled ? <SqlEditorV2 /> : <SqlEditorPage />}</Suspense>;
}

export function SchemaRoute() {
  const { enabled } = useStudioV2();
  return <Suspense fallback={null}>{enabled ? <SchemaV2 /> : <SchemaDesignerPage />}</Suspense>;
}
