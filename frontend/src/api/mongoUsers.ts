import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// A DocumentDB project's own Mongo users (EXC-427). They log in over the Mongo
// protocol only; the password is in the create and rotate answers and nowhere
// else.
export type MongoUserRole = 'readWrite' | 'read';

export interface MongoUser {
  username: string;
  role: MongoUserRole;
  createdAt: string;
}

export interface MongoUserCredential {
  username: string;
  role: MongoUserRole;
  password: string;
}

export const ROLE_LABELS: Record<MongoUserRole, string> = {
  readWrite: 'Read-write',
  read: 'Read-only',
};

// Mirrors the server's rule so an obvious typo is caught before sending; the
// server still decides, including the reserved names.
export const MONGO_USERNAME_PATTERN = /^[a-z][a-z0-9_]{2,62}$/;

// The one MongoDB address Studio shows; userinfo is already encoded. The gateway's certificate is signed by
// the project's own authority, so caFile names the downloaded file, which mongosh and the drivers read from
// the folder they are run in (EXC-1387).
export function mongoAddress(userinfo: string, host: string, port: number | string, tls: boolean, caFile?: string): string {
  const certificate = caFile ? `&tlsCAFile=${caFile}` : '';
  return `mongodb://${userinfo}@${host}:${port}/?tls=${tls}&authMechanism=SCRAM-SHA-256&directConnection=true&retryWrites=false${certificate}`;
}

export function mongoUserUri(
  username: string,
  password: string,
  host: string,
  port: number,
  tls: boolean,
  caFile?: string,
): string {
  return mongoAddress(`${username}:${encodeURIComponent(password)}`, host, port, tls, caFile);
}

const usersPath = (projectId: string) => `/provision/${projectId}/documentdb/users`;
const usersKey = (projectId: string) => ['mongo-users', projectId] as const;

export function useMongoUsers(projectId: string, enabled: boolean) {
  return useQuery({
    queryKey: usersKey(projectId),
    queryFn: async () =>
      (await api.get<{ users: MongoUser[]; limit: number }>(usersPath(projectId))).data,
    enabled: enabled && !!projectId,
  });
}

export function useCreateMongoUser(projectId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (body: { username: string; role: MongoUserRole }) =>
      (await api.post<MongoUserCredential>(usersPath(projectId), body)).data,
    onSuccess: () => client.invalidateQueries({ queryKey: usersKey(projectId) }),
  });
}

export function useRotateMongoUser(projectId: string) {
  return useMutation({
    mutationFn: async (username: string) =>
      (
        await api.post<MongoUserCredential>(
          `${usersPath(projectId)}/${encodeURIComponent(username)}/rotate`,
        )
      ).data,
  });
}

export function useDeleteMongoUser(projectId: string) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async (username: string) => {
      await api.delete(`${usersPath(projectId)}/${encodeURIComponent(username)}`);
    },
    onSuccess: () => client.invalidateQueries({ queryKey: usersKey(projectId) }),
  });
}
