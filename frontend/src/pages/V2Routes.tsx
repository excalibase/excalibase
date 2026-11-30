import { lazy, Suspense } from 'react';
import { useStudioV2 } from '../hooks/useDeploymentMode';
import { SqlEditorPage } from './SqlEditorPage';
import { SchemaDesignerPage } from './SchemaDesignerPage';

const SqlEditorV2 = lazy(() => import('../components/sql/v2/SqlEditorV2').then((m) => ({ default: m.SqlEditorV2 })));
const SchemaV2 = lazy(() => import('../components/schema/v2/SchemaV2').then((m) => ({ default: m.SchemaV2 })));

// A page with a Studio v2 version: the flag picks which one the route shows.
export function SqlEditorRoute() {
  const { enabled } = useStudioV2();
  return enabled ? <Suspense fallback={null}><SqlEditorV2 /></Suspense> : <SqlEditorPage />;
}

export function SchemaRoute() {
  const { enabled } = useStudioV2();
  return enabled ? <Suspense fallback={null}><SchemaV2 /></Suspense> : <SchemaDesignerPage />;
}
