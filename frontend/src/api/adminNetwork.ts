import { api } from './client';

// The Network tab's wire types (EXC-924). They mirror internal/attackview/service.go.

export type AttackWindow = '1h' | '24h';

export interface AttackSource {
  address: string;
  droppedFlows: number;
  synFlows: number;
  failedLogins: number;
}

export interface AttackedDatabase {
  projectId: string;
  name: string;
  org: { id: string; name: string };
  sources: AttackSource[];
}

export interface SharedSource {
  address: string;
  databases: number;
  projectIds: string[];
}

export interface AttackReport {
  // 'host-only' on a single host: no Hubble and no public database port.
  mode: 'cluster' | 'host-only';
  reason?: string;
  window: AttackWindow;
  generatedAt: string;
  // False when the flow stream has no line in 24 hours: the exporter is not shipping.
  sources: { hubbleFlows: boolean };
  databases: AttackedDatabase[];
  sharedSources: SharedSource[];
  // Address rows that could not be tied to exactly one database; shown under none.
  unattributedSeries: number;
}

export const getNetworkAttacks = async (window: AttackWindow) =>
  (await api.get<AttackReport>('/admin/network/attacks', { params: { window } })).data;
