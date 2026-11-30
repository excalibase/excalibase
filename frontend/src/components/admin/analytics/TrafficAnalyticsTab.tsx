import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { useTrafficAnalytics } from '../../../hooks/useAdminAnalytics';
import { formatBytes } from '../../../utils/formatBytes';
import { BarChart } from './BarChart';
import { KpiRow, Lede, Loaded, Notice, Panel, shortDay } from './AnalyticsKit';
import type { TrafficAnalytics } from '../../../api/adminAnalytics';

const ACCENT = 'fill-accent-primary';

function Gaps({ data, requestMetricsOn }: { readonly data: TrafficAnalytics; readonly requestMetricsOn: boolean }) {
  if (data.requestsCollected && data.egressCollected) return null;
  return (
    <Notice title="Some traffic numbers are not collected here.">
      {!data.requestsCollected && (
        <p>
          Request counts come from <code>FEATURE_REQUESTMETRICS</code>{requestMetricsOn ? ' (on here, but no request was sampled in the window; check that REQUEST_METRICS_TARGETS names the graphql and auth pods)' : ' (off on this install)'}.
        </p>
      )}
      {!data.egressCollected && <p>App egress comes from the network meter (<code>FEATURE_NETMETER</code>), which has sampled nothing in the window.</p>}
      <p>Database queries per second is not recorded.</p>
    </Notice>
  );
}

export function TrafficAnalyticsTab() {
  const query = useTrafficAnalytics(true);
  const { enabled: requestMetricsOn } = useFeatureEnabled('requestmetrics');
  return (
    <div className="space-y-4">
      <Lede title="Traffic">Requests, bandwidth and database load.</Lede>
      <Loaded query={query}>
        {(data) => (
          <>
            <Gaps data={data} requestMetricsOn={requestMetricsOn} />
            <KpiRow items={[
              { label: 'API requests', value: data.requestsCollected ? data.requests : null, note: data.requestsCollected ? `last ${data.windowDays} days` : 'not collected yet' },
              { label: 'Egress', value: data.egressCollected ? data.egressBytes : null, display: formatBytes(data.egressBytes), note: data.egressCollected ? `apps, last ${data.windowDays} days` : 'not collected yet' },
              { label: 'DB queries/s', value: null, note: 'not recorded' },
              { label: 'Peak DB connections', value: data.peakConnections, note: `all projects, last ${data.windowDays} days` },
            ]}
            />
            {data.requestsCollected && (
              <Panel title={`API requests per day, last ${data.windowDays} days`} hint="Every project, graphql, REST, auth and realtime; the red part is server errors.">
                <BarChart
                  label="API requests" labels={data.requestsPerDay.map((day) => shortDay(day.day))}
                  series={[data.requestsPerDay.map((day) => day.total - (day.flagged ?? 0)), data.requestsPerDay.map((day) => day.flagged ?? 0)]}
                  seriesClasses={[ACCENT, 'fill-color-error']}
                  tip={(i) => `${data.requestsPerDay[i].total.toLocaleString('en-US')} requests, ${data.requestsPerDay[i].flagged ?? 0} server errors`}
                />
              </Panel>
            )}
            {data.egressCollected && (
              <Panel title={`App egress per day, last ${data.windowDays} days`} hint="What apps sent, from the hourly network meter.">
                <BarChart
                  label="App egress in megabytes" labels={data.egressBytesPerDay.map((day) => shortDay(day.day))}
                  series={[data.egressBytesPerDay.map((day) => Math.round(day.total / 1_000_000))]} seriesClasses={[ACCENT]}
                  tip={(i) => formatBytes(data.egressBytesPerDay[i].total)}
                />
              </Panel>
            )}
            <Panel title={`Peak database connections per day, last ${data.windowDays} days`} hint="The sum of each project's daily peak.">
              <BarChart
                label="Peak database connections" labels={data.peakConnectionsPerDay.map((day) => shortDay(day.day))}
                series={[data.peakConnectionsPerDay.map((day) => day.total)]} seriesClasses={[ACCENT]}
                tip={(i) => `${data.peakConnectionsPerDay[i].total} connections`}
              />
            </Panel>
          </>
        )}
      </Loaded>
    </div>
  );
}
