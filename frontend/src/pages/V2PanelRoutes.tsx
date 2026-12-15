import { lazy } from 'react';
import { DatabaseTabRoute } from './V2PanelRedirects';

const TablesPage = lazy(() => import('./TablesPage').then((m) => ({ default: m.TablesPage })));
const SqlEditorPage = lazy(() => import('./SqlEditorPage').then((m) => ({ default: m.SqlEditorPage })));
const SchemaDesignerPage = lazy(() => import('./SchemaDesignerPage').then((m) => ({ default: m.SchemaDesignerPage })));
const TablePermissionsPage = lazy(() => import('./TablePermissionsPage').then((m) => ({ default: m.TablePermissionsPage })));
const BackupsPage = lazy(() => import('./BackupsPage').then((m) => ({ default: m.BackupsPage })));
const MetricsPage = lazy(() => import('./MetricsPage').then((m) => ({ default: m.MetricsPage })));

// Each database page the panel replaced keeps its URL: with studio_v2 on, the URL opens that tab (or that view of the
// Data tab) of the database panel; with it off the v1 page stays. The route keeps the guards it had.
export const TablesPanelRoute = () => <DatabaseTabRoute tab="data" V1={TablesPage} />;
export const SqlEditorRoute = () => <DatabaseTabRoute tab="data" view="sql" V1={SqlEditorPage} />;
export const SchemaRoute = () => <DatabaseTabRoute tab="data" view="schema" V1={SchemaDesignerPage} />;
export const TablePermissionsRoute = () => <DatabaseTabRoute tab="data" view="api" V1={TablePermissionsPage} />;
export const BackupsRoute = () => <DatabaseTabRoute tab="backups" V1={BackupsPage} />;
export const MetricsRoute = () => <DatabaseTabRoute tab="metrics" V1={MetricsPage} />;
