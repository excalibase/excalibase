import type { DatabaseMetrics } from '../../../types';

// "2 of 60": the client sessions in use against the database's own max_connections.
// The Metrics tab, the overview and the Performance page all print it through here,
// so one project never shows two different figures (EXC-1081).
export function connectionsLabel(active: number | null | undefined, max: number | null | undefined): string | null {
  if (active == null) return null;
  return `${active} of ${max ?? '—'}`;
}

export const CONNECTIONS_UNAVAILABLE = 'Unavailable';

// The connections of one metrics read. A database that is out of free connections cannot be asked how many it
// has: the figure is then "Unavailable" with the reason, never a calm 0 (EXC-1144).
export function connectionsOf(metrics: Pick<DatabaseMetrics, 'activeConnections' | 'maxConnections' | 'connectionsUnavailableReason'> | null | undefined, missing: string): { value: string; reason: string | null } {
  const label = connectionsLabel(metrics?.activeConnections, metrics?.maxConnections);
  if (label != null) return { value: label, reason: null };
  const reason = metrics?.connectionsUnavailableReason ?? null;
  return reason ? { value: CONNECTIONS_UNAVAILABLE, reason } : { value: missing, reason: null };
}
