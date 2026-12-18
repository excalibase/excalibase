import { DatabaseTabRoute } from './V2PanelRedirects';

// Each database page the panel replaced keeps its URL: the URL opens that tab (or that view of the Data tab) of the
// database panel. The route keeps the guards it had.
export const TablesPanelRoute = () => <DatabaseTabRoute tab="data" />;
export const SqlEditorRoute = () => <DatabaseTabRoute tab="data" view="sql" />;
export const SchemaRoute = () => <DatabaseTabRoute tab="data" view="schema" />;
export const TablePermissionsRoute = () => <DatabaseTabRoute tab="data" view="api" />;
export const BackupsRoute = () => <DatabaseTabRoute tab="backups" />;
export const MetricsRoute = () => <DatabaseTabRoute tab="metrics" />;
