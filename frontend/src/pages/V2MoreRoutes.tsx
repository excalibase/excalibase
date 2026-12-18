import { DatabaseTabRoute } from './V2PanelRedirects';

// The database pages that live in the panel's More tab: the old URL opens that view.
// Each route keeps the guards it had (engine, running database).
export const ExtensionsRoute = () => <DatabaseTabRoute tab="more" view="extensions" />;
export const RolesRoute = () => <DatabaseTabRoute tab="more" view="roles" />;
export const RlsRoute = () => <DatabaseTabRoute tab="more" view="rls" />;
export const TriggersRoute = () => <DatabaseTabRoute tab="more" view="triggers" />;
export const TypesRoute = () => <DatabaseTabRoute tab="more" view="types" />;
export const DocumentsRoute = () => <DatabaseTabRoute tab="more" view="documents" />;
export const MongoUsersRoute = () => <DatabaseTabRoute tab="more" view="mongo-users" />;
export const IndexesRoute = () => <DatabaseTabRoute tab="more" view="indexes" />;
export const FunctionsRoute = () => <DatabaseTabRoute tab="more" view="functions" />;
export const MigrationsRoute = () => <DatabaseTabRoute tab="more" view="migrations" />;
export const SnapshotsRoute = () => <DatabaseTabRoute tab="more" view="snapshots" />;
