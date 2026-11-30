import { api } from './client';

// The analytics tabs' wire types (EXC-898). They mirror internal/adminconsole/analytics.go.

export interface DayCount {
  day: string;
  total: number;
  // Suspended sign-ups, or the distinct users behind a day's refusals; absent when zero.
  flagged?: number;
}

export interface FunnelStep {
  label: string;
  count: number;
}

export interface DomainStat {
  domain: string;
  accounts: number;
  suspended: number;
}

export interface UserAnalytics {
  windowDays: number;
  signups: number;
  suspended: number;
  activeLast7Days: number;
  perDay: DayCount[];
  funnel: FunnelStep[];
  domains: DomainStat[];
}

export interface RefusalBrief {
  at: string;
  projectId: string;
  userId: string;
  email: string;
  kind: 'proxy' | 'registry';
  details: string;
  suspended: boolean;
}

export interface AbuseAnalytics {
  windowDays: number;
  perDay: DayCount[];
  proxyRefusals: number;
  registryRefusals: number;
  refusedUsers: number;
  refusedStillActive: number;
  suspended: number;
  latest: RefusalBrief[];
}

export interface TrafficAnalytics {
  windowDays: number;
  peakConnectionsPerDay: DayCount[];
  peakConnections: number;
  // total is requests; flagged is the server errors among them. False when nothing was sampled.
  requestsPerDay: DayCount[];
  requests: number;
  requestsCollected: boolean;
  egressBytesPerDay: DayCount[];
  egressBytes: number;
  egressCollected: boolean;
}

export interface ProjectSize {
  projectId: string;
  projectName: string;
  bytes: number;
}

export interface BackupAnalytics {
  total: number;
  completed: number;
  failed: number;
  inProgress: number;
  lastCompletedAt?: string;
  // total is backups taken; flagged the failed ones.
  perDay: DayCount[];
}

export interface StorageAnalytics {
  windowDays: number;
  databaseBytes: number;
  projectsMeasured: number;
  largest: ProjectSize[];
  objectBytes: number;
  backups: BackupAnalytics;
}

export interface CreditAnalytics {
  orgsWithCredit: number;
  orgsAtZero: number;
  orgsWithPausedServices: number;
  servicesPaused: number;
}

export const getUserAnalytics = async () => (await api.get<UserAnalytics>('/admin/analytics/users')).data;
export const getAbuseAnalytics = async () => (await api.get<AbuseAnalytics>('/admin/analytics/abuse')).data;
export const getTrafficAnalytics = async () => (await api.get<TrafficAnalytics>('/admin/analytics/traffic')).data;
export const getCreditAnalytics = async () => (await api.get<CreditAnalytics>('/admin/analytics/credits')).data;
export const getStorageAnalytics = async () => (await api.get<StorageAnalytics>('/admin/analytics/storage')).data;
