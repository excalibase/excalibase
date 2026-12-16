import { useQuery } from '@tanstack/react-query';
import { api } from '../../../../api/client';
import { Badge } from '../../../ui/v2/Badge';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { tableWrap, tableClass, headRow, th, td } from '../../../services/v2/sections';
import { useRouteProjectId } from '../../../../hooks/useRouteProjectId';
import { serverErrorMessage } from '../../../../utils/serverError';
import { formatInstant } from '../../../../utils/instant';
import type { Alert } from '../../../../api/alerts';
import { EmptyNote, LoadingRows, ProjectPage } from '../ProjectPage';

// The alerts of the project in the URL; other projects' alerts are on their own pages.
export function AlertsV2() {
  const projectId = useRouteProjectId();
  const alerts = useQuery({
    queryKey: ['alerts', 'project', projectId],
    queryFn: async () => (await api.get<Alert[]>(`/alerts/project/${projectId}`)).data,
    enabled: !!projectId,
  });
  return (
    <ProjectPage testId="alerts-page" title="Alerts" description="What fired on this project's services, and whether it is still firing.">
      {alerts.isLoading && <LoadingRows label="Loading alerts" />}
      {alerts.isError && <ErrorState title="The alerts could not be loaded" onRetry={() => { void alerts.refetch(); }}>{serverErrorMessage(alerts.error, 'Nothing was changed; try again in a moment.')}</ErrorState>}
      {alerts.isSuccess && alerts.data.length === 0 && <EmptyNote>No alerts.</EmptyNote>}
      {alerts.isSuccess && alerts.data.length > 0 && (
        <div className={tableWrap}>
          <table className={tableClass}>
            <thead><tr className={headRow}>
              {['Severity', 'Instance', 'Metric', 'Message', 'Fired at', 'State'].map((h) => <th key={h} className={th}>{h}</th>)}
            </tr></thead>
            <tbody>
              {alerts.data.map((a) => (
                <tr key={a.id}>
                  <td className={td}><Badge tone={a.severity === 'CRITICAL' ? 'bad' : 'warn'}>{a.severity}</Badge></td>
                  <td className={td}>{a.projectId}</td>
                  <td className={`${td} font-mono text-xs`}>{a.metric?.replaceAll('_', ' ')}</td>
                  <td className={td}>{a.message}</td>
                  <td className={td}>{a.timestamp ? formatInstant(a.timestamp) : '—'}</td>
                  <td className={td}><Badge tone={a.resolved ? 'ok' : 'bad'}>{a.resolved ? 'Resolved' : 'Firing'}</Badge></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </ProjectPage>
  );
}
