import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useSingleHostState } from './useDeploymentMode';
import { dismissBehaviourReviews, getBehaviourReviews, getNetRawContainers, recreateNetRawContainer, getFailedProjects, getOverview, getStuckAccountDeletions, getStuckContainers, getSuspensions, getUserDetail, listAudit, listConsoleOrgs, listConsoleUsers, suspendUser, unsuspendUser, type AuditFilter, type AuditPage, type ListQuery } from '../api/adminConsole';

export const useOverview = () => useQuery({ queryKey: ['admin', 'console', 'overview'], queryFn: getOverview, staleTime: 15_000 });

// The needs-attention lists load a page at a time as the admin scrolls.
const attentionList = <T,>(key: string, read: (cursor?: string) => Promise<{ items: T[]; total: number; nextCursor?: string }>) =>
  ({
    queryKey: ['admin', 'console', 'attention', key],
    queryFn: ({ pageParam }: { pageParam: string | undefined }) => read(pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last: { nextCursor?: string }) => last.nextCursor || undefined,
    staleTime: 15_000,
  });

export const useSuspensions = () => useInfiniteQuery(attentionList('suspensions', getSuspensions));
export const useFailedProjects = () => useInfiniteQuery(attentionList('failed-projects', getFailedProjects));
export const useStuckContainers = () => useInfiniteQuery(attentionList('stuck-containers', getStuckContainers));
export const useStuckAccountDeletions = () => useInfiniteQuery(attentionList('stuck-account-deletions', getStuckAccountDeletions));

export const useConsoleUsers = (query: ListQuery) =>
  useQuery({
    queryKey: ['admin', 'console', 'users', query],
    queryFn: () => listConsoleUsers(query),
    placeholderData: keepPreviousData,
    staleTime: 10_000,
  });

export const useConsoleOrgs = (query: ListQuery) =>
  useQuery({
    queryKey: ['admin', 'console', 'orgs', query],
    queryFn: () => listConsoleOrgs(query),
    placeholderData: keepPreviousData,
    staleTime: 10_000,
  });

// Suspending or unsuspending changes what every console table says, so each
// one is read again.
export const useAccountAction = (action: 'suspend' | 'unsuspend') => {
  const client = useQueryClient();
  return useMutation({
    mutationFn: ({ userId, reason, reasonCode }: { userId: string; reason: string; reasonCode?: string }) =>
      action === 'suspend' ? suspendUser(userId, reason, reasonCode) : unsuspendUser(userId, reason),
    onSuccess: () => {
      client.invalidateQueries({ queryKey: ['admin'] });
      client.invalidateQueries({ queryKey: ['instances'] });
    },
  });
};

// The audit log loads a page at a time; the cursor is the server's keyset token.
export const useAuditLog = (filter: AuditFilter) =>
  useInfiniteQuery({
    queryKey: ['admin', 'audit', filter],
    queryFn: ({ pageParam }: { pageParam: string | undefined }) => listAudit(filter, pageParam),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last: AuditPage) => last.nextCursor || undefined,
    staleTime: 10_000,
  });

export const useUserDetail = (userId: string) =>
  useQuery({
    queryKey: ['admin', 'account', userId], queryFn: () => getUserDetail(userId), staleTime: 10_000,
    // Asked again while the server still closes or opens the account's services, so the page says by itself when it is done.
    refetchInterval: (query) => (query.state.data?.suspension.unfinished ? 10_000 : false),
  });

export const useBehaviourReviews = () =>
  useQuery({ queryKey: ['admin', 'console', 'behaviour'], queryFn: getBehaviourReviews, staleTime: 15_000 });

// One request for every review id of a group, closed all together or not at all.
export const useDismissBehaviour = () => {
  const client = useQueryClient();
  return useMutation({
    mutationFn: async ({ ids, reason }: { ids: number[]; reason: string }) => {
      await dismissBehaviourReviews(ids, reason);
    },
    onSettled: () => client.invalidateQueries({ queryKey: ['admin', 'console', 'behaviour'] }),
  });
};

// The single host's tenant containers that still hold NET_RAW. The route is mounted on a single host only, so
// it is asked for there and nowhere else, and only once the install's config says which it is.
export const useNetRawContainers = () => {
  const { singleHost } = useSingleHostState();
  return useQuery({ queryKey: ['admin', 'tenant-containers', 'net-raw'], queryFn: getNetRawContainers, enabled: singleHost, staleTime: 15_000, retry: false });
};

// A recreate restarts one database, so it is asked for one container at a time and the list is read again after it.
export const useRecreateNetRaw = () => {
  const client = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => recreateNetRawContainer(name),
    onSettled: () => client.invalidateQueries({ queryKey: ['admin', 'tenant-containers'] }),
  });
};
