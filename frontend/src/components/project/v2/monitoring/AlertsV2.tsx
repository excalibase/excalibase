import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { api } from '../../../../api/client';
import { Badge } from '../../../ui/v2/Badge';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { TabStrip } from '../../../ui/v2/TabStrip';
import { tableWrap, tableClass, headRow, th, td } from '../../../services/v2/sections';
import { useRouteProjectId } from '../../../../hooks/useRouteProjectId';
import { serverErrorMessage } from '../../../../utils/serverError';
import { formatInstant } from '../../../../utils/instant';
import { alertName, type Alert } from '../../../../api/alerts';
import { EmptyNote, LoadingRows, ProjectPage } from '../ProjectPage';

type View = 'open' | 'recent';

const TABS = [{ key: 'open', label: 'Open' }, { key: 'recent', label: 'Recent' }] as const;
const OPEN_HEADS = ['Severity', 'Database', 'What', 'Message', 'Fired at', 'State'];
const RECENT_HEADS = ['Severity', 'Database', 'What', 'Message', 'Fired at', 'Resolved at', 'State'];

function resolvedAtText(alert: Alert): string {
  if (!alert.resolved) return '—';
  return alert.resolvedAt ? formatInstant(alert.resolvedAt) : 'Time not recorded';
}

// The alerts of the project in the URL; other projects' alerts are on their own pages. Open is what is firing
// now; Recent is the history, so an alert that resolved an hour ago can still be read.
export function AlertsV2() {
  const projectId = useRouteProjectId();
  const [view, setView] = useState<View>('open');
  const recent = view === 'recent';
  const alerts = useQuery({
    queryKey: ['alerts', 'project', projectId, view],
    queryFn: async () => (await api.get<Alert[]>(`/alerts/project/${projectId}${recent ? '?recent=1' : ''}`)).data,
    enabled: !!projectId,
  });
  return (
    <ProjectPage testId="alerts-page" title="Alerts" description="What fired on this project's services, and whether it is still firing.">
      <TabStrip label="Alert views" tabs={TABS} active={view} onSelect={(key) => setView(key as View)} />
      {alerts.isLoading && <LoadingRows label="Loading alerts" />}
      {alerts.isError && <ErrorState title="The alerts could not be loaded" onRetry={() => { void alerts.refetch(); }}>{serverErrorMessage(alerts.error, 'Nothing was changed; try again in a moment.')}</ErrorState>}
      {alerts.isSuccess && alerts.data.length === 0 && <EmptyNote>No alerts.</EmptyNote>}
      {alerts.isSuccess && alerts.data.length > 0 && (
        <div className={tableWrap}>
          <table className={tableClass}>
            <thead><tr className={headRow}>
              {(recent ? RECENT_HEADS : OPEN_HEADS).map((h) => <th key={h} className={th}>{h}</th>)}
            </tr></thead>
            <tbody>
              {alerts.data.map((a) => (
                <tr key={a.id}>
                  <td className={td}><Badge tone={a.severity === 'CRITICAL' ? 'bad' : 'warn'}>{a.severity}</Badge></td>
                  <td className={td}>{a.projectName ?? 'This database'}</td>
                  <td className={td}>{alertName(a.metric)}</td>
                  <td className={td}>{a.message}</td>
                  <td className={td}>{a.timestamp ? formatInstant(a.timestamp) : '—'}</td>
                  {recent && <td className={td}>{resolvedAtText(a)}</td>}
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
