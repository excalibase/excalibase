import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// The Studio notice banner (EXC-950). They mirror internal/banner.

export type NoticeLevel = 'info' | 'warning' | 'incident';

export const NOTICE_LEVELS: readonly NoticeLevel[] = ['info', 'warning', 'incident'];
export const NOTICE_MAX_TEXT = 280;

// What a signed-in developer is told: the text, its level and an optional https link.
export interface ActiveNotice {
  id: string;
  text: string;
  level: NoticeLevel;
  link?: string;
  endsAt: string;
}

// A row in the admin's list.
export interface AdminNotice extends ActiveNotice {
  startsAt: string;
  createdBy: string;
  createdAt: string;
}

export interface NoticeDraft {
  text: string;
  level: NoticeLevel;
  link?: string;
  endsAt: string;
}

const ACTIVE_KEY = ['notices', 'active'] as const;
const ADMIN_KEY = ['notices', 'admin'] as const;
// The server keeps its answer for seconds; asking more often only costs a request.
const REFRESH_MS = 60_000;

export function useActiveNotice() {
  return useQuery({
    queryKey: ACTIVE_KEY,
    queryFn: async () => (await api.get<{ notice: ActiveNotice | null }>('/notices/active')).data.notice ?? null,
    staleTime: 30_000,
    refetchInterval: REFRESH_MS,
    // The banner is optional: a failed request shows nothing and is never retried loudly.
    retry: false,
  });
}

export function useAdminNotices() {
  return useQuery({
    queryKey: ADMIN_KEY,
    queryFn: async () => (await api.get<{ notices: AdminNotice[] }>('/admin/console/notices')).data.notices,
  });
}

function useRefreshing<T, V>(send: (variables: V) => Promise<T>) {
  const client = useQueryClient();
  return useMutation({
    mutationFn: send,
    onSuccess: () => client.invalidateQueries({ queryKey: ['notices'] }),
  });
}

export function usePostNotice() {
  return useRefreshing(async (draft: NoticeDraft) => (await api.post<AdminNotice>('/admin/console/notices', draft)).data);
}

export function useEndNotice() {
  return useRefreshing(async (id: string) => (await api.post(`/admin/console/notices/${encodeURIComponent(id)}/end`)).data);
}
