import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import type { DatabaseInstance } from '../types';

// A database's read replicas, as GET /api/provision/{projectId}/replicas/ lists them (EXC-956).
// lag is how far a running replica is behind its source; it is absent while the replica is being
// built or when it could not be read.
// While it is not streaming, bytes is what the source wrote since; a number nobody measured is absent.
export interface ReplicaLag {
  streaming: boolean;
  bytes?: number;
  seconds?: number;
  // Absent on a server from before EXC-1604.
  state?: 'receiving' | 'not_receiving' | 'lost' | 'source_stopped' | 'unknown';
  // When the source made the last change the replica holds.
  dataUntil?: string;
}

export interface ReadReplica {
  projectId: string;
  projectName: string;
  status: string;
  // A running replica that is down or cannot be read (EXC-1202).
  databaseState?: 'DOWN' | 'UNKNOWN';
  lag?: ReplicaLag;
  // A promotion was asked for and has not ended; its status is read from the promotion route.
  promoting?: boolean;
}

// The route answers the replicas under one key.
interface ReplicaList {
  replicas: ReadReplica[];
}

const path = (projectId: string) => `/provision/${projectId}/replicas/`;
const key = (projectId: string) => ['read-replicas', projectId];

export const useReadReplicas = (projectId: string, enabled: boolean) =>
  useQuery({
    queryKey: key(projectId),
    queryFn: async () => (await api.get<ReplicaList>(path(projectId))).data.replicas,
    enabled,
    retry: false,
    refetchInterval: 30_000,
  });

// Why a replica's build failed is on the replica's own record, not in the list.
export const useFailedReplica = (replicaId: string, enabled: boolean) =>
  useQuery({
    queryKey: ['replica-failure', replicaId],
    queryFn: async () => (await api.get<DatabaseInstance>(`/provision/${replicaId}`)).data,
    enabled,
    retry: false,
  });

// A promotion runs in the background: the POST answers 202 with where it stands, and the status is read until it
// is done or failed. message is a safe sentence, present only when it failed (EXC-956).
export type PromotionState = 'pending' | 'running' | 'done' | 'failed';

export interface ReplicaPromotion {
  replicaId: string;
  state: PromotionState;
  message?: string;
  statusUrl: string;
}

const PROMOTION_POLL_MS = 2000;
// Polls every two seconds until the promotion is done or failed, or a read of it fails: a 404 or an error would only
// be asked again, forever.
export const promotionRefetchInterval = (query: { state: { data?: { state: PromotionState }; error?: unknown } }) =>
  query.state.error || isPromotionSettled(query.state.data?.state) ? false : PROMOTION_POLL_MS;

export const isPromotionSettled = (state: PromotionState | undefined) => state === 'done' || state === 'failed';

// Promotion is one way: the replica leaves its source and stands alone.
// Asking again after a failure starts from a clean status, not the failed one still held.
export const usePromoteReplica = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (replicaId: string) => (await api.post<ReplicaPromotion>(`${path(projectId)}${replicaId}/promote`)).data,
    onMutate: (replicaId: string) => queryClient.removeQueries({ queryKey: ['replica-promotion', projectId, replicaId] }),
  });
};

// Reads a promotion until it settles; a promotion that finished refreshes the replica list and the projects.
export const useReplicaPromotion = (projectId: string, replicaId: string, enabled: boolean) => {
  const queryClient = useQueryClient();
  return useQuery({
    queryKey: ['replica-promotion', projectId, replicaId],
    queryFn: async () => {
      const promotion = (await api.get<ReplicaPromotion>(`${path(projectId)}${replicaId}/promotion`)).data;
      if (promotion.state === 'done') {
        void queryClient.invalidateQueries({ queryKey: key(projectId) });
        void queryClient.invalidateQueries({ queryKey: ['projects'] });
      }
      return promotion;
    },
    enabled,
    retry: false,
    gcTime: 0,
    refetchInterval: promotionRefetchInterval,
  });
};
