import { lazy } from 'react';
import { DatabaseTabRoute } from './V2PanelRedirects';

const TablesPage = lazy(() => import('./TablesPage').then((m) => ({ default: m.TablesPage })));

// The table browser is the database panel's Data tab: with studio_v2 on, its old URL opens that tab.
// The route keeps the guards it had (a database, running); the panel applies the same ones.
export const TablesPanelRoute = () => <DatabaseTabRoute tab="data" V1={TablesPage} />;
