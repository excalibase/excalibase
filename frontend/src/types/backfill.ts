// One batched backfill as the API shows it (EXC-935).
export interface Backfill {
  id: string;
  schema?: string;
  table: string;
  sql: string;
  status: 'running' | 'waiting_for_lock' | 'done' | 'stopped' | 'failed';
  message?: string;
  rowsDone: number;
  batches: number;
  // 0 to 1, or null when the key is not an integer and no fraction can be told.
  progress: number | null;
  batchSize: number;
  pauseMs: number;
  stopRequested: boolean;
  createdAt: string;
  updatedAt: string;
}

export interface StartBackfill {
  sql: string;
  batchSize: number;
  pauseMs: number;
}

export const isActive = (backfill: Backfill) => backfill.status === 'running' || backfill.status === 'waiting_for_lock';
