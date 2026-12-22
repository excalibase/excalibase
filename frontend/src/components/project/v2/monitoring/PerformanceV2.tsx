import { useState } from 'react';
import { toast } from 'sonner';
import { TabStrip } from '../../../ui/v2/TabStrip';
import { useRouteProjectId } from '../../../../hooks/useRouteProjectId';
import { useEnablePerformanceInsights, usePerformanceSummary, useTopQueries, useWaitEvents } from '../../../../hooks/usePerformance';
import { serverErrorMessage } from '../../../../utils/serverError';
import { LoadingRows, PageSection, ProjectPage } from '../ProjectPage';
import { OverviewPanel, QueriesPanel, WaitsPanel } from './PerformancePanels';
import { RoleGate } from '../../../shared/RoleGate';

const TABS = [{ key: 'summary', label: 'Overview' }, { key: 'queries', label: 'Top queries' }, { key: 'waits', label: 'Wait events' }] as const;
type TabKey = (typeof TABS)[number]['key'];

function isStatStatementsMissing(err: unknown): boolean {
  const data = (err as { response?: { data?: { hint?: string; error?: string } } } | null)?.response?.data;
  return data?.hint?.includes('pg_stat_statements') === true || String(data?.error ?? '').includes('pg_stat_statements');
}

// Query time, cache use and what the sessions wait on. Needs the pg_stat_statements extension.
export function PerformanceV2() {
  const projectId = useRouteProjectId();
  const [tab, setTab] = useState<TabKey>('summary');
  const summary = usePerformanceSummary(projectId);
  const queries = useTopQueries(projectId, 15);
  const waits = useWaitEvents(projectId);
  const enable = useEnablePerformanceInsights(projectId);
  const loading = summary.isLoading || queries.isLoading || waits.isLoading;
  const missing = summary.data?.available === false || [summary.error, queries.error, waits.error].some(isStatStatementsMissing);

  const turnOn = () => enable.mutate(undefined, {
    onSuccess: (r) => toast.success(r.status ?? 'Enabled: the database restarts in about 30 seconds'),
    onError: (err) => toast.error(serverErrorMessage(err, 'Failed to enable')),
  });

  return (
    <ProjectPage testId="performance-page" title="Performance" description="Query time, cache use and what sessions wait on.">
      {loading && <LoadingRows label="Loading performance data" />}
      {!loading && missing && (
        <PageSection id="perf-off" title="Performance Insights not enabled">
          <p className="text-sm text-text-secondary">
            The <code>pg_stat_statements</code> extension is required to track query execution time, call counts and cache efficiency.
            It is not active on <b className="text-text-primary">{projectId}</b>.
          </p>
          <ul className="list-disc space-y-1 pl-5 text-sm text-text-secondary">
            <li>Top slow queries: see which queries take the most time</li>
            <li>Cache hit ratio: watch how well the buffer cache works</li>
            <li>Wait events: find lock contention and I/O waits</li>
          </ul>
          <RoleGate projectId={projectId} need="admin" what="turning statistics on" className="space-y-2">
            <div className="flex flex-wrap items-center gap-3">
              <button type="button" className="pri" disabled={enable.isPending} onClick={turnOn}>
                {enable.isPending ? 'Enabling…' : 'Enable pg_stat_statements'}
              </button>
              <span className="text-xs text-text-tertiary">Triggers a rolling database restart: about 30 seconds, no data loss.</span>
            </div>
          </RoleGate>
        </PageSection>
      )}
      {!loading && !missing && (
        <>
          <TabStrip label="Performance views" tabs={TABS} active={tab} onSelect={(key) => setTab(key as TabKey)} />
          <div role="tabpanel" aria-label={TABS.find((t) => t.key === tab)?.label}>
            {tab === 'summary' && <OverviewPanel result={summary} />}
            {tab === 'queries' && <QueriesPanel result={queries} />}
            {tab === 'waits' && <WaitsPanel result={waits} />}
          </div>
        </>
      )}
    </ProjectPage>
  );
}
