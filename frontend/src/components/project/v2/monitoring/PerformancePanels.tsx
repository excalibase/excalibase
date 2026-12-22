import type { UseQueryResult } from '@tanstack/react-query';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { tableWrap, tableClass, headRow, th, td } from '../../../services/v2/sections';
import { serverErrorMessage } from '../../../../utils/serverError';
import type { PerformanceSummary, QueryStat, WaitEvent } from '../../../../hooks/usePerformance';
import { EmptyNote } from '../ProjectPage';
import { connectionsLabel } from '../../../services/v2/connectionsLabel';

const DASH = '—';
const pct = (n: number | null | undefined) => (n == null ? DASH : `${n.toFixed(1)}%`);
function ms(n: number | null | undefined) {
  if (n == null) return DASH;
  return n >= 1000 ? `${(n / 1000).toFixed(2)}s` : `${n.toFixed(1)}ms`;
}

function Failed({ title, error, retry }: { readonly title: string; readonly error: unknown; readonly retry: () => void }) {
  return <ErrorState title={title} onRetry={retry}>{serverErrorMessage(error, 'Your data is safe; try again in a moment.')}</ErrorState>;
}

export function OverviewPanel({ result }: { readonly result: UseQueryResult<PerformanceSummary> }) {
  const { data, isError, error, refetch } = result;
  if (isError) return <Failed title="Performance data unavailable" error={error} retry={() => { void refetch(); }} />;
  if (!data) return <EmptyNote>No data yet.</EmptyNote>;
  const cards: [string, string | number][] = [
    ['Cache hit ratio', pct(data.cacheHitRatio)],
    ['Active connections', connectionsLabel(data.activeConnections, data.maxConnections) ?? DASH],
    ['Database size', data.databaseSize || DASH],
    ['Slow queries', data.slowQueryCount ?? DASH],
    ['Average query time', ms(data.avgQueryTimeMs)],
  ];
  return (
    <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
      {cards.map(([label, value]) => (
        <div key={label} className="rounded-lg border border-border-primary bg-bg-secondary p-4">
          <dt className="text-xs text-text-tertiary">{label}</dt>
          <dd className="text-lg font-semibold text-text-primary">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

export function QueriesPanel({ result }: { readonly result: UseQueryResult<QueryStat[]> }) {
  const { data = [], isError, error, refetch } = result;
  if (isError) return <Failed title="Query stats unavailable" error={error} retry={() => { void refetch(); }} />;
  if (data.length === 0) return <EmptyNote>No query stats yet.</EmptyNote>;
  return (
    <div className={tableWrap}>
      <table className={tableClass}>
        <thead><tr className={headRow}>
          <th className={th}>Query</th><th className={`${th} text-right`}>Calls</th><th className={`${th} text-right`}>Total time</th>
          <th className={`${th} text-right`}>Average time</th><th className={`${th} text-right`}>Rows</th>
        </tr></thead>
        <tbody>
          {data.map((q, i) => (
            <tr key={`${i}-${q.query?.slice(0, 20)}`}>
              <td className={`${td} max-w-xs truncate font-mono text-xs`} title={q.query}>{q.query}</td>
              <td className={`${td} text-right`}>{q.calls?.toLocaleString()}</td>
              <td className={`${td} text-right`}>{ms(q.totalExecTimeMs)}</td>
              <td className={`${td} text-right text-warn-text`}>{ms(q.avgExecTimeMs)}</td>
              <td className={`${td} text-right`}>{q.rows?.toLocaleString()}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function WaitsPanel({ result }: { readonly result: UseQueryResult<WaitEvent[]> }) {
  const { data = [], isError, error, refetch } = result;
  if (isError) return <Failed title="Wait events unavailable" error={error} retry={() => { void refetch(); }} />;
  if (data.length === 0) return <EmptyNote>No active wait events: the database is idle.</EmptyNote>;
  return (
    <div className={tableWrap}>
      <table className={tableClass}>
        <thead><tr className={headRow}><th className={th}>Wait type</th><th className={th}>Event</th><th className={`${th} text-right`}>Sessions</th></tr></thead>
        <tbody>
          {data.map((w) => (
            <tr key={`${w.waitEventType}-${w.waitEvent}`}>
              <td className={td}>{w.waitEventType}</td>
              <td className={td}>{w.waitEvent ?? DASH}</td>
              <td className={`${td} text-right text-warn-text`}>{w.count}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
