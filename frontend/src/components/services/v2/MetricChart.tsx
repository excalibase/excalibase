// One metric over time, as the Metrics board draws it: a title, the value now, a line, and the limit it is read against.
export interface ChartPoint {
  readonly value: number | null;
}

const WIDTH = 300;
const HEIGHT = 90;

function polyline(values: readonly number[], max: number): string {
  const step = values.length > 1 ? WIDTH / (values.length - 1) : WIDTH;
  return values.map((value, index) => `${(index * step).toFixed(1)},${(HEIGHT - 1 - (Math.min(value, max) / max) * (HEIGHT - 2)).toFixed(1)}`).join(' ');
}

interface MetricChartProps {
  readonly title: string;
  readonly now: string;
  readonly limit: string;
  readonly points: readonly ChartPoint[];
  // The top of the scale: 100 for a share.
  readonly max: number;
}

export function MetricChart({ title, now, limit, points, max }: MetricChartProps) {
  const values = points.flatMap((point) => (point.value == null ? [] : [point.value]));
  const top = Math.max(max, ...values, 1);
  return (
    <figure className="m-0 flex flex-col gap-3 rounded-[10px] border border-border-primary bg-surface-card p-4" data-testid={`chart-${title.toLowerCase()}`}>
      <figcaption className="flex justify-between gap-2"><b>{title}</b><span className="text-text-tertiary">{now}</span></figcaption>
      {values.length > 1 ? (
        <svg viewBox={`0 0 ${WIDTH} ${HEIGHT}`} width="100%" height={HEIGHT} role="img" aria-label={`${title} over time`}>
          <line x1="0" y1={HEIGHT - 1} x2={WIDTH} y2={HEIGHT - 1} stroke="var(--border-secondary)" />
          <line x1="0" y1={HEIGHT / 2} x2={WIDTH} y2={HEIGHT / 2} stroke="var(--border-secondary)" strokeDasharray="3 4" />
          <polyline points={polyline(values, top)} fill="none" stroke="rgb(var(--purple-400))" strokeWidth="2" />
        </svg>
      ) : (
        <p className="flex h-[90px] items-center text-xs text-text-tertiary">Not enough readings yet to draw a line.</p>
      )}
      <div className="text-xs text-text-tertiary">{limit}</div>
    </figure>
  );
}
