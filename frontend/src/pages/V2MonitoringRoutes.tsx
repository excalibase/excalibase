import { lazy } from 'react';
import { flagged } from './flagged';
import { AuthSettingsPage } from './AuthSettingsPage';
import { MetricsPage } from './MetricsPage';
import { LogExplorerPage } from './LogExplorerPage';
import { SlowQueriesPage } from './SlowQueriesPage';
import { QueryActivityPage } from './QueryActivityPage';
import { AdvisorsPage } from './AdvisorsPage';

const AuthSettingsV2 = lazy(() => import('../components/auth/v2/AuthSettingsV2').then((m) => ({ default: m.AuthSettingsV2 })));
const MetricsV2 = lazy(() => import('../components/monitoring/v2/MetricsV2').then((m) => ({ default: m.MetricsV2 })));
const LogsV2 = lazy(() => import('../components/monitoring/v2/LogsV2').then((m) => ({ default: m.LogsV2 })));
const SlowQueriesV2 = lazy(() => import('../components/monitoring/v2/SlowQueriesV2').then((m) => ({ default: m.SlowQueriesV2 })));
const QueryActivityV2 = lazy(() => import('../components/monitoring/v2/QueryActivityV2').then((m) => ({ default: m.QueryActivityV2 })));
const AdvisorsV2 = lazy(() => import('../components/monitoring/v2/AdvisorsV2').then((m) => ({ default: m.AdvisorsV2 })));

export const AuthSettingsRoute = flagged(AuthSettingsPage, AuthSettingsV2);
export const MetricsRoute = flagged(MetricsPage, MetricsV2);
export const LogsRoute = flagged(LogExplorerPage, LogsV2);
export const SlowQueriesRoute = flagged(SlowQueriesPage, SlowQueriesV2);
export const QueryActivityRoute = flagged(QueryActivityPage, QueryActivityV2);
export const AdvisorsRoute = flagged(AdvisorsPage, AdvisorsV2);
