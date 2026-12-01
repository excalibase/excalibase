import { lazy, Suspense } from 'react';
import type { ComponentType } from 'react';
import { useStudioV2 } from '../hooks/useDeploymentMode';
import { AuthSettingsPage } from './AuthSettingsPage';
import { MetricsPage } from './MetricsPage';
import { LogExplorerPage } from './LogExplorerPage';
import { SlowQueriesPage } from './SlowQueriesPage';
import { AdvisorsPage } from './AdvisorsPage';

const AuthSettingsV2 = lazy(() => import('../components/auth/v2/AuthSettingsV2').then((m) => ({ default: m.AuthSettingsV2 })));
const MetricsV2 = lazy(() => import('../components/monitoring/v2/MetricsV2').then((m) => ({ default: m.MetricsV2 })));
const LogsV2 = lazy(() => import('../components/monitoring/v2/LogsV2').then((m) => ({ default: m.LogsV2 })));
const SlowQueriesV2 = lazy(() => import('../components/monitoring/v2/SlowQueriesV2').then((m) => ({ default: m.SlowQueriesV2 })));
const AdvisorsV2 = lazy(() => import('../components/monitoring/v2/AdvisorsV2').then((m) => ({ default: m.AdvisorsV2 })));

// A page with a Studio v2 version: the flag picks which one the route shows.
function flagged(V1: ComponentType, V2: ComponentType) {
  return function FlaggedRoute() {
    const { enabled } = useStudioV2();
    return enabled ? <Suspense fallback={null}><V2 /></Suspense> : <V1 />;
  };
}

export const AuthSettingsRoute = flagged(AuthSettingsPage, AuthSettingsV2);
export const MetricsRoute = flagged(MetricsPage, MetricsV2);
export const LogsRoute = flagged(LogExplorerPage, LogsV2);
export const SlowQueriesRoute = flagged(SlowQueriesPage, SlowQueriesV2);
export const AdvisorsRoute = flagged(AdvisorsPage, AdvisorsV2);
