import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// A database's read replicas, as GET /api/provision/{projectId}/replicas/ lists them (EXC-956).
// lag is how far a running replica is behind its source; it is absent while the replica is being
// built or when it could not be read.
export interface ReplicaLag {
  streaming: boolean;
  bytes: number;
  seconds: number;
}

export interface ReadReplica {
  projectId: string;
  projectName: string;
  status: string;
  lag?: ReplicaLag;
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

// Promotion is one way: the replica leaves its source and stands alone.
export const usePromoteReplica = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (replicaId: string) => (await api.post(`${path(projectId)}${replicaId}/promote`)).data,
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: key(projectId) });
      void queryClient.invalidateQueries({ queryKey: ['projects'] });
    },
  });
};
