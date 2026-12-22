// "2 of 60": the client sessions in use against the database's own max_connections.
// The Metrics tab, the overview and the Performance page all print it through here,
// so one project never shows two different figures (EXC-1081).
export function connectionsLabel(active: number | null | undefined, max: number | null | undefined): string | null {
  if (active == null) return null;
  return `${active} of ${max ?? '—'}`;
}
