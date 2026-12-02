import { api } from './client';

// Isolating a database under attack (EXC-921). Mirrors internal/service/db_isolation.go.

export type IsolationAction = 'isolate' | 'restore';

export interface IsolationStatus {
  // 'host-only' on a single host: one address, nothing to move.
  mode: 'cluster' | 'host-only';
  available: boolean;
  reason?: string;
  isolated: string[];
}

export interface IsolationResult {
  projectId: string;
  host: string;
  pool: 'default' | 'quarantine';
  serviceAddress: string;
  dnsAddress?: string;
}

export const getIsolationStatus = async () => (await api.get<IsolationStatus>('/admin/db-isolation')).data;

export const moveDatabase = async (projectId: string, action: IsolationAction, reason: string) =>
  (await api.post<IsolationResult>(`/admin/db-isolation/${encodeURIComponent(projectId)}/${action}`, { reason })).data;
