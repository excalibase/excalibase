// Running queries (EXC-739): what a project's database is doing now, PostgreSQL only.
export interface ActivitySession {
  pid: number;
  backendStart: string;
  role: string;
  state: string;
  waitEventType?: string;
  waitEvent?: string;
  durationMs: number;
  blockedBy?: number[];
  statement?: string;
  statementAvailable: boolean;
  statementTruncated?: boolean;
  lastStatement?: boolean;
  note?: string;
}

export interface LockNode {
  pid: number;
  role?: string;
  state?: string;
  waitEvent?: string;
  durationMs?: number;
  hidden?: boolean;
  blocking?: LockNode[];
}

export interface ActivityReport {
  engine: string;
  total: number;
  sessions: ActivitySession[];
  locks: LockNode[];
  canCancel: boolean;
  canExplain: boolean;
}

export const activityPath = (projectId: string) => `/provision/${encodeURIComponent(projectId)}/activity/`;
export const cancelPath = (projectId: string) => `/provision/${encodeURIComponent(projectId)}/activity/cancel`;
export const explainPath = (projectId: string) => `/schema/${encodeURIComponent(projectId)}/explain`;

// Cancel stops a running statement. A session that is idle, even inside a transaction, has none: ending it means closing its connection.
export const isCancellable = (session: ActivitySession) => session.state === 'active';

export function formatActivityDuration(ms: number): string {
  if (ms < 1000) return `${Math.max(0, Math.round(ms))} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)} s`;
  if (ms < 3_600_000) return `${Math.floor(ms / 60_000)} min ${Math.floor((ms % 60_000) / 1000)} s`;
  return `${Math.floor(ms / 3_600_000)} h ${Math.floor((ms % 3_600_000) / 60_000)} min`;
}
