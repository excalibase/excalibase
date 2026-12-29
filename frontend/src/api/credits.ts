import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import { API_BASE } from './base';

// What the credit routes answer (EXC-866). Money is whole micro-dollars; every
// amount a person reads goes through dollars() so no float arithmetic touches it.

export interface CreditLot {
  id: number;
  kind: string;
  originalMicros: number;
  remainingMicros: number;
  expiresAt: string | null;
  createdAt: string;
}

export interface CreditEntry {
  id: number;
  kind: 'grant_trial' | 'grant_admin' | 'adjust_admin' | 'usage' | 'expire';
  amountMicros: number;
  actor: string;
  reason: string;
  periodStart?: string;
  periodEnd?: string;
  createdAt: string;
  // A usage line also says what the credit could not pay (uncovered_micros).
  details?: Record<string, unknown>;
}

export type TrialState = 'none' | 'needs_terms' | 'pending' | 'granted' | 'refused';

export interface CreditBurn {
  perDayMicros: number;
  days: { day: string; micros: number }[];
  runOutAt: string | null;
}

export interface PausedForCredit {
  kind: 'database' | 'app' | 'functions';
  projectId: string;
  serviceId: string;
  name: string;
  pausedAt: string;
}

// What the $0 rules say about the org; null while usage is not billed.
export interface CreditZero {
  atZero: boolean;
  lowCredit: boolean;
  // The day compute above the free allowance pauses; null while the org has credit.
  graceEndsAt: string | null;
  graceDays: number;
  paused: PausedForCredit[];
  // Whether anything runs above the free allowance; absent when the server could not tell.
  willPause?: boolean;
}

export interface CreditOverview {
  orgId: string;
  balanceMicros: number;
  lots: CreditLot[];
  entries: CreditEntry[];
  burn: CreditBurn;
  metering: boolean;
  nextExpiry: string | null;
  trial: { state: TrialState; amountMicros: number; days: number };
  billedIn: string;
  termsVersion: string;
  termsUrl: string;
  zero?: CreditZero | null;
}

// A grant still on its way is read again, so a page left open catches up by itself.
export const creditsPollInterval = (overview: CreditOverview | undefined): number | false =>
  overview?.trial?.state === 'pending' ? 10_000 : false;

export const creditsKey = (orgId: string | undefined) => ['credits', orgId] as const;

export function useOrgCredits(orgId: string | undefined, enabled: boolean) {
  return useQuery({
    queryKey: creditsKey(orgId),
    queryFn: async () => (await api.get<CreditOverview>(`/orgs/${orgId}/credits/`)).data,
    enabled: enabled && Boolean(orgId),
    staleTime: 30_000,
    refetchInterval: (query) => creditsPollInterval(query.state.data),
  });
}

export function useAcceptCreditTerms(orgId: string | undefined) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (version: string) => (await api.post<{ accepted: boolean; outcome: string }>('/credits/terms', { version })).data,
    onSuccess: () => client.invalidateQueries({ queryKey: creditsKey(orgId) }),
  });
}

export interface AdminCreditChange {
  orgId: string;
  amountMicros: number;
  reason: string;
  expiresAt?: string;
  key: string;
  // The admin's current authenticator code; the server refuses a missing, wrong or used one.
  stepUpCode: string;
}

// An admin's grant (positive) or take-back (negative); the key makes a retried click one entry.
export function useAdminCreditChange() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async ({ orgId, key, ...body }: AdminCreditChange) =>
      (await api.post(`/admin/console/orgs/${orgId}/credits`, body, { headers: { 'Idempotency-Key': key } })).data,
    onSuccess: (_data, { orgId }) => client.invalidateQueries({ queryKey: creditsKey(orgId) }),
  });
}

// The session cookie is the credential, so a plain link downloads the CSV.
export function statementCsvHref(orgId: string, month: string): string {
  return `${API_BASE}/orgs/${orgId}/credits/statement?month=${encodeURIComponent(month)}&format=csv`;
}
