import { lazy } from 'react';
import { useParams } from 'react-router-dom';
import { useProjectRole } from '../hooks/useProjectRole';
import { flagged } from './flagged';
import { AuthSettingsPage } from './AuthSettingsPage';
import { LogExplorerPage } from './LogExplorerPage';
import { SlowQueriesPage } from './SlowQueriesPage';
import { QueryActivityPage } from './QueryActivityPage';
import { AdvisorsPage } from './AdvisorsPage';
import { DatabaseTabRoute } from './V2PanelRedirects';

const AuthSettingsV2 = lazy(() => import('../components/auth/v2/AuthSettingsV2').then((m) => ({ default: m.AuthSettingsV2 })));
const LogsV2 = lazy(() => import('../components/monitoring/v2/LogsV2').then((m) => ({ default: m.LogsV2 })));
const SlowQueriesV2 = lazy(() => import('../components/monitoring/v2/SlowQueriesV2').then((m) => ({ default: m.SlowQueriesV2 })));
const QueryActivityV2 = lazy(() => import('../components/monitoring/v2/QueryActivityV2').then((m) => ({ default: m.QueryActivityV2 })));

export const AuthSettingsRoute = flagged(AuthSettingsPage, AuthSettingsV2);
export const LogsRoute = flagged(LogExplorerPage, LogsV2);
export const SlowQueriesRoute = flagged(SlowQueriesPage, SlowQueriesV2);
export const QueryActivityRoute = flagged(QueryActivityPage, QueryActivityV2);

// The advisors name permission rules, so the server reads them for a Developer and above (EXC-902).
function AdvisorsV1() {
  const { projectId } = useParams<{ projectId: string }>();
  const { canDevelop, isLoading } = useProjectRole(projectId ?? '');
  if (isLoading) return null;
  if (!canDevelop) {
    return <p className="p-6 text-sm text-text-secondary">Advisors are for Developers and above. Ask an Admin for the Developer role.</p>;
  }
  return <AdvisorsPage />;
}

// With studio_v2 on the URL opens the database panel's More tab (which asks the same of the role); with it off the v1 page stays.
export const AdvisorsRoute = () => <DatabaseTabRoute tab="more" view="advisors" V1={AdvisorsV1} />;
