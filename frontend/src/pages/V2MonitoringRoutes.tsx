import { lazy } from 'react';
import { DatabaseTabRoute } from './V2PanelRedirects';

export const AuthSettingsRoute = lazy(() => import('../components/auth/v2/AuthSettingsV2').then((m) => ({ default: m.AuthSettingsV2 })));
export const LogsRoute = lazy(() => import('../components/monitoring/v2/LogsV2').then((m) => ({ default: m.LogsV2 })));
export const SlowQueriesRoute = lazy(() => import('../components/monitoring/v2/SlowQueriesV2').then((m) => ({ default: m.SlowQueriesV2 })));
export const QueryActivityRoute = lazy(() => import('../components/monitoring/v2/QueryActivityV2').then((m) => ({ default: m.QueryActivityV2 })));

// The advisors page is the database panel's More tab (which asks the same of the role).
export const AdvisorsRoute = () => <DatabaseTabRoute tab="more" view="advisors" />;
