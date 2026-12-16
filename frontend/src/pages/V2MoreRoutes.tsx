import { lazy } from 'react';
import { DatabaseTabRoute } from './V2PanelRedirects';

const ExtensionsPage = lazy(() => import('./ExtensionsPage').then((m) => ({ default: m.ExtensionsPage })));
const RolesPage = lazy(() => import('./RolesPage').then((m) => ({ default: m.RolesPage })));
const RlsPage = lazy(() => import('./RlsPage').then((m) => ({ default: m.RlsPage })));
const TriggersPage = lazy(() => import('./TriggersPage').then((m) => ({ default: m.TriggersPage })));
const TypesPage = lazy(() => import('./TypesPage').then((m) => ({ default: m.TypesPage })));
const DocumentsPage = lazy(() => import('./DocumentsPage').then((m) => ({ default: m.DocumentsPage })));
const MongoUsersPage = lazy(() => import('./MongoUsersPage').then((m) => ({ default: m.MongoUsersPage })));
const IndexesPage = lazy(() => import('./IndexesPage').then((m) => ({ default: m.IndexesPage })));
const FunctionsPage = lazy(() => import('./FunctionsPage').then((m) => ({ default: m.FunctionsPage })));
const MigrationsPage = lazy(() => import('./MigrationsPage').then((m) => ({ default: m.MigrationsPage })));
const SnapshotsPage = lazy(() => import('./SnapshotsPage').then((m) => ({ default: m.SnapshotsPage })));

// The database pages that live in the panel's More tab: with studio_v2 on the old URL opens that view, with it off the v1 page stays.
// Each route keeps the guards it had (engine, running database).
export const ExtensionsRoute = () => <DatabaseTabRoute tab="more" view="extensions" V1={ExtensionsPage} />;
export const RolesRoute = () => <DatabaseTabRoute tab="more" view="roles" V1={RolesPage} />;
export const RlsRoute = () => <DatabaseTabRoute tab="more" view="rls" V1={RlsPage} />;
export const TriggersRoute = () => <DatabaseTabRoute tab="more" view="triggers" V1={TriggersPage} />;
export const TypesRoute = () => <DatabaseTabRoute tab="more" view="types" V1={TypesPage} />;
export const DocumentsRoute = () => <DatabaseTabRoute tab="more" view="documents" V1={DocumentsPage} />;
export const MongoUsersRoute = () => <DatabaseTabRoute tab="more" view="mongo-users" V1={MongoUsersPage} />;
export const IndexesRoute = () => <DatabaseTabRoute tab="more" view="indexes" V1={IndexesPage} />;
export const FunctionsRoute = () => <DatabaseTabRoute tab="more" view="functions" V1={FunctionsPage} />;
export const MigrationsRoute = () => <DatabaseTabRoute tab="more" view="migrations" V1={MigrationsPage} />;
export const SnapshotsRoute = () => <DatabaseTabRoute tab="more" view="snapshots" V1={SnapshotsPage} />;
