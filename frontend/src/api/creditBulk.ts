import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// Granting credit to many orgs at once (EXC-1006). Money is whole micro-dollars on the wire's reads and
// whole cents on its writes; the server turns cents into micros once.

export interface BulkFilter {
  // Accounts created before this instant (RFC 3339).
  createdBefore: string;
  // Leave out orgs that already hold a grant of the campaign.
  excludeGranted: boolean;
}

export interface BulkRow {
  orgId: string;
  ownerId: string;
  ownerEmail: string;
}

export interface BulkPreview {
  count: number;
  rows: BulkRow[];
  truncated: boolean;
}

export interface BulkProgress {
  campaign: string;
  granted: number;
  applied: number;
  pending: number;
  skippedAlready: number;
  skippedIneligible: number;
  failed: number;
  // False when the run stopped before the end of the audience: run it again to carry on.
  done: boolean;
}

export interface BulkCampaign {
  campaign: string;
  amountMicros: number;
  reason: string;
  createdBy: string;
  createdAt: string;
  filter: BulkFilter;
  orgs: number;
  applied: number;
  pending: number;
  appliedMicros: number;
  pendingMicros: number;
}

export interface BulkCreateRequest {
  filter: BulkFilter;
  amountCents: number;
  reason: string;
  campaign: string;
  // The admin's current authenticator code; the server refuses a missing, wrong or used one.
  stepUpCode: string;
}

const BASE = '/admin/console/credits/bulk-grants';
export const bulkCampaignsKey = ['admin', 'credits', 'bulk-grants'] as const;

export function usePreviewBulk() {
  return useMutation({
    mutationFn: async (body: { filter: BulkFilter; campaign?: string }) => (await api.post<BulkPreview>(`${BASE}/preview`, body)).data,
  });
}

export function useCreateBulk() {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (body: BulkCreateRequest) => (await api.post<BulkProgress>(BASE, body)).data,
    onSettled: () => client.invalidateQueries({ queryKey: bulkCampaignsKey }),
  });
}

export function useBulkCampaigns(enabled: boolean) {
  return useQuery({
    queryKey: bulkCampaignsKey,
    queryFn: async () => (await api.get<{ campaigns: BulkCampaign[] }>(BASE)).data.campaigns,
    enabled,
    staleTime: 10_000,
  });
}
