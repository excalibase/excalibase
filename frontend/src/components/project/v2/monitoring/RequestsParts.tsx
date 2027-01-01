import { useState } from 'react';
import { Area, AreaChart, CartesianGrid, Legend, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from 'recharts';
import { cn } from '../../../../utils/cn';
import { AXIS_TICK } from '../../../../utils/chartTheme';
import {
  FAMILY_LABELS, REQUEST_FAMILIES, errorRateSeries, familySummaries, formatLatency, formatRate, latencySeries, realtimeSeries, requestSeries, stepLabel,
  type RequestCharts as Charts, type RequestFamily, type RequestRange,
} from '../../../../utils/requestCharts';
import { card } from '../../../services/v2/sections';
import { tableWrap, tableClass, headRow, th, td } from '../../../services/v2/sections';

const FAMILY_COLORS: Record<RequestFamily, string> = { graphql: '#e535ab', rest: '#3b82f6', auth: '#10b981' };
const TOOLTIP = {
  contentStyle: { backgroundColor: 'var(--surface-card)', border: '1px solid var(--border-primary)', borderRadius: '8px' },
  labelStyle: { color: 'var(--text-primary)' },
  itemStyle: { color: 'var(--text-secondary)' },
};

interface SegmentedProps<T extends string> {
  readonly options: readonly T[];
  readonly value: T;
  readonly onChange: (next: T) => void;
  readonly label: (option: T) => string;
  readonly name: string;
}

export function Segmented<T extends string>({ options, value, onChange, label, name }: SegmentedProps<T>) {
  return (
    <div role="group" aria-label={name} className="inline-flex overflow-hidden rounded-lg border border-border-secondary">
      {options.map((option) => (
        <button key={option} type="button" aria-pressed={option === value} onClick={() => onChange(option)}
          className={cn('px-3 py-1.5 text-xs font-medium', option === value ? 'bg-accent-primary text-white' : 'text-text-secondary hover:bg-surface-hover')}>
          {label(option)}
        </button>
      ))}
    </div>
  );
}

export function RequestSummary({ charts }: { readonly charts: Charts }) {
  return (
    <div className={tableWrap}>
      <table className={tableClass}>
        <thead><tr className={headRow}>{['Surface', 'Requests', 'Error rate', 'p50', 'p95'].map((h) => <th key={h} className={th}>{h}</th>)}</tr></thead>
        <tbody>
          {familySummaries(charts).map((s) => (
            <tr key={s.family}>
              <td className={td}>{FAMILY_LABELS[s.family]}</td>
              {s.family === 'realtime' ? (
                <td className={`${td} text-text-secondary`} colSpan={4}>peak {s.connections.toLocaleString()} open connections, {s.messages.toLocaleString()} messages delivered</td>
              ) : (
                <>
                  <td className={td}>{s.requests.toLocaleString()}</td>
                  <td className={td}>{formatRate(s.errorRate)}</td>
                  <td className={td}>{formatLatency(s.p50Ms)}</td>
                  <td className={td}>{formatLatency(s.p95Ms)}</td>
                </>
              )}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function ChartCard({ title, aside, children }: { readonly title: string; readonly aside?: React.ReactNode; readonly children: React.ReactElement }) {
  return (
    <section aria-label={title} className={card}>
      <div className="flex items-center justify-between"><h2 className="text-sm font-semibold text-text-primary">{title}</h2>{aside}</div>
      <ResponsiveContainer width="100%" height={240}>{children}</ResponsiveContainer>
    </section>
  );
}

export function RequestCharts({ charts, range }: { readonly charts: Charts; readonly range: RequestRange }) {
  const [family, setFamily] = useState<RequestFamily>('graphql');
  const tick = (timestamp: string) => stepLabel(timestamp, range);
  const axes = (unit?: string) => (
    <>
      <CartesianGrid strokeDasharray="3 3" stroke="var(--border-primary)" />
      <XAxis dataKey="timestamp" tickFormatter={tick} stroke="var(--text-tertiary)" tick={AXIS_TICK} minTickGap={24} />
      <YAxis stroke="var(--text-tertiary)" tick={AXIS_TICK} unit={unit} />
      <Tooltip labelFormatter={(label) => tick(String(label))} {...TOOLTIP} />
      <Legend />
    </>
  );
  return (
    <div className="grid grid-cols-1 gap-4 xl:grid-cols-2">
      <ChartCard title="Requests">
        <AreaChart data={requestSeries(charts)}>
          {axes()}
          {REQUEST_FAMILIES.map((name) => (
            <Area key={name} type="monotone" dataKey={name} name={FAMILY_LABELS[name]} stackId="requests" stroke={FAMILY_COLORS[name]} fill={FAMILY_COLORS[name]} fillOpacity={0.25} strokeWidth={2} />
          ))}
        </AreaChart>
      </ChartCard>
      <ChartCard title="Error rate">
        <LineChart data={errorRateSeries(charts)}>
          {axes('%')}
          <Line type="monotone" dataKey="clientErrors" name="4xx and GraphQL errors" stroke="var(--warn-text)" dot={false} strokeWidth={2} />
          <Line type="monotone" dataKey="serverErrors" name="5xx" stroke="var(--bad-text)" dot={false} strokeWidth={2} />
        </LineChart>
      </ChartCard>
      <ChartCard title="Latency" aside={<Segmented options={REQUEST_FAMILIES} value={family} onChange={setFamily} label={(n) => FAMILY_LABELS[n]} name="Latency surface" />}>
        <LineChart data={latencySeries(charts, family)}>
          {axes(' ms')}
          <Line type="monotone" dataKey="p50" name="p50" stroke="#3b82f6" dot={false} strokeWidth={2} />
          <Line type="monotone" dataKey="p95" name="p95" stroke="rgb(var(--purple-400))" dot={false} strokeWidth={2} />
        </LineChart>
      </ChartCard>
      <ChartCard title="Realtime">
        <LineChart data={realtimeSeries(charts)}>
          {axes()}
          <Line type="monotone" dataKey="connections" name="Open connections" stroke="var(--ok-text)" dot={false} strokeWidth={2} />
          <Line type="monotone" dataKey="messages" name="Messages delivered" stroke="#6946e6" dot={false} strokeWidth={2} />
        </LineChart>
      </ChartCard>
    </div>
  );
}
