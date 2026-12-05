import { useState } from 'react';
import type { SuspendResult } from '../api/adminConsole';
import { serverErrorMessage } from '../utils/serverError';
import { useAccountAction } from './useAdminConsole';

export interface SuspensionRequest {
  readonly action: 'suspend' | 'unsuspend';
  readonly userId: string;
  readonly reason: string;
  readonly reasonCode?: string;
}

// Runs the last suspend or unsuspend again with the same reason, for a result
// that left serving undone (EXC-845). The server accepts the repeat; the page
// no longer offers the action for the account's new state, so the notice does.
export function useRetrySuspension(onResult: (result: SuspendResult) => void) {
  const suspend = useAccountAction('suspend');
  const unsuspend = useAccountAction('unsuspend');
  const [last, setLast] = useState<SuspensionRequest | null>(null);
  const [error, setError] = useState<string | undefined>();
  const retry = async () => {
    if (!last) return;
    setError(undefined);
    const run = last.action === 'unsuspend' ? unsuspend : suspend;
    try {
      onResult(await run.mutateAsync({ userId: last.userId, reason: last.reason, reasonCode: last.reasonCode }));
    } catch (failure) {
      setError(serverErrorMessage(failure, 'The retry failed'));
    }
  };
  return { remember: (request: SuspensionRequest) => { setLast(request); setError(undefined); }, retry: last ? retry : undefined, retrying: suspend.isPending || unsuspend.isPending, error };
}
