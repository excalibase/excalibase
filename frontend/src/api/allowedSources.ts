import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// Who may reach a project's public database port (EXC-665), as
// GET /api/projects/{projectId}/db-endpoint/allowed-sources serves it.
// unset: never chosen (a port opened before allow-lists admits any address);
// any: every address by choice; listed: only `sources`; host: a single host's
// database, on its loopback only.
export type SourceAccess = 'unset' | 'any' | 'listed' | 'host';

export interface AllowedSources {
  projectId: string;
  access: SourceAccess;
  sources: string[];
  max: number;
  publicEnabled: boolean;
  singleHost?: boolean;
  canChange: boolean;
  // The address this browser reaches the platform from, for "Add my address".
  callerAddress: string;
}

export interface AllowedSourcesChange {
  allowAny: boolean;
  sources: string[];
}

const path = (projectId: string) => `/projects/${projectId}/db-endpoint/allowed-sources`;
const key = (projectId: string) => ['allowed-sources', projectId];

// The query's options, shared by the hook and by callers that read many projects at once.
export const allowedSourcesQuery = (projectId: string, enabled: boolean) => ({
  queryKey: key(projectId),
  queryFn: async () => (await api.get<AllowedSources>(path(projectId))).data,
  enabled,
  retry: false,
  staleTime: 30_000,
});

export const useAllowedSources = (projectId: string, enabled: boolean) => useQuery(allowedSourcesQuery(projectId, enabled));

export const useSetAllowedSources = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (change: AllowedSourcesChange) =>
      (await api.put<AllowedSources>(path(projectId), change.allowAny ? { allowAny: true } : { sources: change.sources })).data,
    onSuccess: (saved) => {
      queryClient.setQueryData(key(projectId), saved);
      // The allow-list decides whether blocked addresses are enforced or only stored (EXC-923).
      void queryClient.invalidateQueries({ queryKey: ['db-bans', projectId] });
    },
  });
};

// A bare address is the host itself; the server checks everything else.
export const hostRange = (address: string): string => {
  if (address.includes('/')) return address;
  const bits = address.includes(':') ? 128 : 32;
  return `${address}/${bits}`;
};

const MAPPED_IPV4 = /^::ffff:(\d{1,3}(?:\.\d{1,3}){3})$/i;

// An entry or address is IPv6 when it has a colon; an IPv4-mapped IPv6 address
// is written in its IPv4 form, as the server asks.
export const ipv4Form = (address: string): string => MAPPED_IPV4.exec(address)?.[1] ?? address;
export const isIPv6 = (address: string): boolean => address.includes(':');

// What "Add my address" may offer. The server needs at least one IPv4 entry (the
// public database address is IPv4), so an IPv6 caller is offered only once the
// draft holds one (EXC-1099).
export type CallerOffer = { kind: 'add'; address: string } | { kind: 'ipv4-first'; address: string };

export function callerOffer(callerAddress: string, draft: readonly string[]): CallerOffer {
  const address = ipv4Form(callerAddress);
  if (!isIPv6(address) || draft.some((entry) => !isIPv6(entry))) return { kind: 'add', address };
  return { kind: 'ipv4-first', address };
}
