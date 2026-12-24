import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import type { CredentialsResponse } from '../types';

export const CREDENTIALS_POLL_CAP_MS = 15 * 60_000;
const FIRST_DELAY_MS = 3_000;
const LONGEST_DELAY_MS = 15_000;

// A project in one of these will not get a login by waiting: its build
// failed, or it is being or about to be removed.
const NO_LOGIN_COMING = new Set(['FAILED', 'DELETING', 'PENDING_DELETION', 'BACKUPS_PENDING_DELETE']);
// The one answer waiting does not change: not allowed to see it. A database
// still being built answers 503, or 409 ("has no database") and 404 until it is
// recorded (EXC-1256), so those are asked again.
const FORBIDDEN = 403;

function statusOf(error: unknown): number | undefined {
  return (error as { response?: { status?: number } } | null)?.response?.status;
}

// An answer given before the build ended can lack the login: that one is not it.
function hasLogin(answer: CredentialsResponse | undefined): boolean {
  return !!answer?.username && !!answer.databaseName;
}

// The credentials of a project that may still be building: asks again with a
// growing pause until they name the login, then stops. It stops too on an answer
// waiting cannot change, for a project that will not get a login, and after a
// time cap, and says so with gaveUp.
export function useCredentialsWhenReady(projectId: string, projectStatus?: string) {
  const [capped, setCapped] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setCapped(true), CREDENTIALS_POLL_CAP_MS);
    return () => clearTimeout(timer);
  }, [projectId]);

  const noLoginComing = projectStatus !== undefined && NO_LOGIN_COMING.has(projectStatus);
  const query = useQuery({
    queryKey: ['credentials', projectId],
    queryFn: async () => (await api.get<CredentialsResponse>(`/provision/${projectId}/credentials`)).data,
    enabled: !!projectId && !capped && !noLoginComing,
    retry: false,
    refetchOnWindowFocus: false,
    refetchInterval: (current) => {
      if (hasLogin(current.state.data)) return false;
      if (statusOf(current.state.error) === FORBIDDEN) return false;
      const asked = current.state.errorUpdateCount + current.state.dataUpdateCount;
      return Math.min(FIRST_DELAY_MS * 1.5 ** asked, LONGEST_DELAY_MS);
    },
  });

  const credentials = hasLogin(query.data) ? query.data : undefined;
  const forbidden = statusOf(query.error) === FORBIDDEN;
  return { credentials, gaveUp: !credentials && (capped || noLoginComing || forbidden) };
}
