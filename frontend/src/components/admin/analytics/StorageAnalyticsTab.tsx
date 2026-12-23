import type { StorageAnalytics } from '../../../api/adminAnalytics';
import { useStorageAnalytics } from '../../../hooks/useAdminAnalytics';
import { formatBytes } from '../../../utils/formatBytes';
import { BarChart } from './BarChart';
import { KpiRow, Lede, Loaded, Notice, Panel, shortDay } from './AnalyticsKit';
import { countOf } from '../../../utils/plural';

const ACCENT = 'fill-accent-primary';
const ERROR = 'fill-color-error';

function Largest({ rows }: { readonly rows: StorageAnalytics['largest'] }) {
  return (
    <table className="w-full text-sm">
      <thead>
        <tr className="text-left text-xs text-text-tertiary border-b border-border-primary">
          <th className="py-2 font-medium">Project</th>
          <th className="py-2 font-medium text-right">Database size</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((row) => (
          <tr key={row.projectId} className="border-b border-border-primary last:border-b-0">
            <td className="py-2">{row.projectName} <span className="font-mono text-xs text-text-tertiary">{row.projectId}</span></td>
            <td className="py-2 text-right tabular-nums">{formatBytes(row.bytes)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function Body({ data }: { readonly data: StorageAnalytics }) {
  const measured = data.projectsMeasured > 0;
  const { backups } = data;
  const lastCompleted = backups.lastCompletedAt ? `; last completed ${backups.lastCompletedAt.slice(0, 16).replace('T', ' ')} UTC` : '';
  return (
    <div className="space-y-4">
      {!measured && (
        <Notice title="No database size was sampled in the last hour.">
          <p>The sampler records each database&apos;s size once a minute; check that it is running on the leading replica.</p>
        </Notice>
      )}
      <KpiRow items={[
        { label: 'Database size', value: measured ? data.databaseBytes : null, display: formatBytes(data.databaseBytes), note: measured ? `${countOf(data.projectsMeasured, 'project')}, latest sample` : 'not sampled' },
        { label: 'Backups', value: backups.total === 0 ? null : backups.completed, note: backups.total === 0 ? `none recorded in ${data.windowDays} days` : `completed of ${backups.total}, last ${data.windowDays} days`, tone: backups.failed > 0 ? 'bad' : 'neutral' },
        { label: 'File storage', value: data.objectBytes, display: data.objectBytes === 0 ? '0 B' : formatBytes(data.objectBytes), note: 'app buckets' },
        { label: 'Volume pool', value: null, note: 'see the Capacity tab' },
      ]}
      />
      {measured && (
        <Panel title="Largest databases" hint="Each project's newest size sample.">
          <Largest rows={data.largest} />
        </Panel>
      )}
      {backups.total > 0 && (
        <Panel title={`Backups per day, last ${data.windowDays} days`} hint={`${backups.failed} failed, ${backups.inProgress} running${lastCompleted}.`}>
          <BarChart
            label="Backups" labels={backups.perDay.map((day) => shortDay(day.day))} every={5}
            series={[backups.perDay.map((day) => day.total - (day.flagged ?? 0)), backups.perDay.map((day) => day.flagged ?? 0)]}
            seriesClasses={[ACCENT, ERROR]}
            tip={(i) => `${countOf(backups.perDay[i].total, 'backup')}, ${backups.perDay[i].flagged ?? 0} failed`}
          />
        </Panel>
      )}
    </div>
  );
}

export function StorageAnalyticsTab() {
  const query = useStorageAnalytics(true);
  return (
    <div className="space-y-4">
      <Lede title="Storage">Disk used by databases, files and backups.</Lede>
      <Loaded query={query}>{(data) => <Body data={data} />}</Loaded>
    </div>
  );
}
