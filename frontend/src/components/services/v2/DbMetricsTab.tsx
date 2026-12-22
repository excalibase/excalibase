import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useCurrentMetrics, useMetricsHistory } from '../../../hooks/useMetrics';
import { SlowQueriesView } from '../../../pages/SlowQueriesPage';
import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { sentence } from '../../../utils/sentence';
import { databaseSize } from '../../../utils/databaseSize';
import type { DatabaseInstance, DatabaseMetrics, MetricsHistory, PodMetrics } from '../../../types';
import { MetricsEndpointCard } from '../../MetricsEndpointCard';
import { ProjectContainersSection } from '../../monitoring/ProjectContainersSection';
import { formatWhen } from '../../containers/appCopy';
import { Spinner, ToneBadge } from '../../containers/ContainerBits';
import { StatusBadge } from '../../shared/StatusBadge';
import { MetricChart, type ChartPoint } from './MetricChart';
import { Fact, Notice, Section } from './sections';
import { connectionsLabel } from './connectionsLabel';

const NOT_AVAILABLE = 'Not available';
const HISTORY_POINTS = 30;

function plural(count: number | null | undefined): string {
  if (count == null) return '';
  return ` (${count} ${count === 1 ? 'instance' : 'instances'})`;
}

function cpuText(m: DatabaseMetrics): { value: string; limit?: string } {
  const value = m.cpuUsageCores == null ? NOT_AVAILABLE : `${m.cpuUsageCores.toFixed(2)} cores`;
  return { value, limit: m.cpuLimitCores == null ? undefined : `/ ${m.cpuLimitCores} limit${plural(m.instanceCount)}` };
}

function memoryText(m: DatabaseMetrics): { value: string; limit?: string } {
  const value = m.memoryUsageMB == null ? NOT_AVAILABLE : `${m.memoryUsageMB} MB`;
  return { value, limit: m.memoryLimitMB == null ? undefined : `/ ${m.memoryLimitMB} MB limit` };
}

function Cards({ metrics, history }: { readonly metrics: DatabaseMetrics; readonly history: MetricsHistory | undefined }) {
  const cpu = cpuText(metrics);
  const memory = memoryText(metrics);
  const size = databaseSize(metrics);
  const measured = (history?.metrics ?? []).filter((m) => m.metricsAvailable);
  const drawn = hasUsage(measured.map((m) => ({ cpu: m.cpuUsagePercent, memory: m.memoryUsagePercent })));
  const series = (pick: (m: DatabaseMetrics) => number | null): ChartPoint[] => (drawn ? measured.map((m) => ({ value: pick(m) })) : []);
  const connections = connectionsLabel(metrics.activeConnections, metrics.maxConnections) ?? NOT_AVAILABLE;
  return (
    <>
      <div className="grid grid-cols-[repeat(auto-fit,minmax(260px,1fr))] gap-3.5">
        <MetricChart title="CPU" now={cpu.value} limit={cpu.limit ?? ''} points={series((m) => m.cpuUsagePercent)} max={100} />
        <MetricChart title="Memory" now={memory.value} limit={memory.limit ?? ''} points={series((m) => m.memoryUsagePercent)} max={100} />
        <MetricChart title="Storage" now={metrics.storageLimit ?? NOT_AVAILABLE} limit={size ? `${size} used` : ''} points={series((m) => m.diskUsagePercent)} max={100} />
        <MetricChart title="Connections" now={connections} limit="Active connections against the limit" points={series((m) => m.activeConnections)} max={metrics.maxConnections ?? 1} />
      </div>
      <dl className="grid grid-cols-2 gap-4 sm:grid-cols-3">
        <Fact label="Health">{metrics.healthStatus ? <StatusBadge status={metrics.healthStatus} /> : NOT_AVAILABLE}</Fact>
        <Fact label="Last backup"><span className="text-base font-semibold">{metrics.lastBackupTime ? formatWhen(metrics.lastBackupTime) : 'None'}</span></Fact>
      </dl>
    </>
  );
}

function Bar({ value, max, color }: { readonly value: number; readonly max: number; readonly color: string }) {
  const percent = max > 0 ? Math.min((value / max) * 100, 100) : 0;
  return (
    <div className="mt-1 h-1.5 w-full rounded-full bg-bg-tertiary">
      <div className={`h-1.5 rounded-full ${color}`} style={{ width: `${percent}%` }} />
    </div>
  );
}

function InstanceRow({ instance }: { readonly instance: PodMetrics }) {
  return (
    <li data-testid={`instance-${instance.name}`} className="space-y-2 py-3">
      <div className="flex items-center justify-between gap-2">
        <span className="break-all font-mono text-xs text-text-primary">{instance.name}</span>
        <ToneBadge label={instance.role} tone={instance.role === 'primary' ? 'progress' : 'neutral'} />
      </div>
      <div className="grid grid-cols-2 gap-3 text-xs text-text-secondary">
        <div>
          CPU {instance.cpuCores.toFixed(3)} / {instance.cpuLimitCores}
          <Bar value={instance.cpuCores} max={instance.cpuLimitCores} color="bg-blue-500" />
        </div>
        <div>
          Memory {instance.memoryMB} / {instance.memoryLimitMB} MB
          <Bar value={instance.memoryMB} max={instance.memoryLimitMB} color="bg-purple-500" />
        </div>
      </div>
    </li>
  );
}

// A history with nothing but zeros or one reading has no line worth drawing.
const hasUsage = (points: readonly { cpu: number | null; memory: number | null }[]) => points.length > 1 && points.some((p) => (p.cpu ?? 0) > 0 || (p.memory ?? 0) > 0);

function Unavailable({ reason }: { readonly reason: string | null }) {
  return (
    <Section id="db-metrics-unavailable" title="Metrics unavailable">
      <p className="text-sm text-text-secondary">{reason ? sentence(reason) : 'Usage cannot be read from the database right now.'}</p>
    </Section>
  );
}

function Readings({ projectId, metrics }: { readonly projectId: string; readonly metrics: DatabaseMetrics }) {
  const { data: history } = useMetricsHistory(projectId, HISTORY_POINTS);
  const instances = metrics.pods ?? [];
  return (
    <>
      <Cards metrics={metrics} history={history} />
      {instances.length > 0 && (
        <Section id="db-instances" title="Instances">
          <ul className="divide-y divide-border-primary">{instances.map((i) => <InstanceRow key={i.name} instance={i} />)}</ul>
        </Section>
      )}
    </>
  );
}

// The history is asked for only when there are readings to chart.
function Body({ projectId, metrics }: { readonly projectId: string; readonly metrics: DatabaseMetrics }) {
  if (!metrics.metricsAvailable) return <Unavailable reason={metrics.unavailableReason} />;
  return <Readings projectId={projectId} metrics={metrics} />;
}

function PerformanceHeader({ actions }: { readonly actions?: React.ReactNode }) {
  return <div className="flex flex-wrap items-center justify-end gap-2">{actions}</div>;
}

type MetricsView = 'resources' | 'performance';

function ViewSwitch({ view, onView, projectId }: { readonly view: MetricsView; readonly onView: (view: MetricsView) => void; readonly projectId: string }) {
  const option = (key: MetricsView, label: string) => (
    <button type="button" aria-pressed={view === key} onClick={() => onView(key)}
      className={`min-h-9 px-3.5 text-[13px] ${view === key ? 'bg-surface-hover text-text-primary' : 'text-text-secondary hover:text-text-primary'}`}>{label}</button>
  );
  return (
    <div className="flex flex-wrap items-center gap-2">
      <div className="flex overflow-hidden rounded-lg border border-border-primary">{option('resources', 'Resources')}{option('performance', 'Performance')}</div>
      <Link to={`/project/${encodeURIComponent(projectId)}/monitoring/alerts`} className="btn ml-auto">Alerts</Link>
    </div>
  );
}

// Live use against the plan's limits, then the history, host containers and the
// Prometheus endpoint where those features are on.
export function DbMetricsTab({ project }: { readonly project: DatabaseInstance }) {
  const { data: metrics, isLoading } = useCurrentMetrics(project.projectId);
  const { enabled: hostMetrics } = useFeatureEnabled('hostmetrics');
  const [view, setView] = useState<MetricsView>('resources');
  return (
    <div className="space-y-5" data-testid="db-metrics">
      <ViewSwitch view={view} onView={setView} projectId={project.projectId} />
      {view === 'performance' ? (
        <section aria-label="Performance" className="space-y-3">
          <SlowQueriesView Header={PerformanceHeader} />
          <p className="text-xs text-text-tertiary">Query text is shown without parameter values. <Link to={`/project/${encodeURIComponent(project.projectId)}?service=database&tab=data&view=sql`} className="text-purple-400 hover:underline">Open in SQL editor to EXPLAIN</Link></p>
        </section>
      ) : (
        <>
          {isLoading && <Spinner />}
          {!isLoading && metrics == null && <Notice>No metrics yet.</Notice>}
          {metrics != null && <Body projectId={project.projectId} metrics={metrics} />}
          {hostMetrics && <ProjectContainersSection projectId={project.projectId} />}
          <MetricsEndpointCard projectId={project.projectId} />
        </>
      )}
    </div>
  );
}
