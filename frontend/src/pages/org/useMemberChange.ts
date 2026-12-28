import { useState } from 'react';
import { isAxiosError } from 'axios';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { timedOut } from '../../utils/requestTimeout';
import { serverErrorMessage, serverErrorStatus } from '../../utils/serverError';
import { membersKey } from './useOrgMembers';

const MAY_BE_DONE = 'No clear answer came back. The change may have been made: look at the list before you try again.';

// No answer at all, or a gateway's in place of the server's. A timeout has its own words.
export function mayBeDone(err: unknown): boolean {
  const status = serverErrorStatus(err);
  if (status !== undefined) return status === 502 || status === 504;
  return isAxiosError(err) && !timedOut(err);
}

// Sends one change to the organization's people and says why it failed. However it ends, the page reads again who is
// there, who is accountable and what the viewer may do: a refusal or a lost answer means what is shown may be old.
export function useMemberChange(orgId: string) {
  const client = useQueryClient();
  const [error, setError] = useState<string | null>(null);
  const reread = () => Promise.all([membersKey(orgId), ['org', orgId], ['org-access', orgId], ['iam-member-policies', orgId]].map((queryKey) => client.invalidateQueries({ queryKey })));
  const change = useMutation({
    mutationFn: (action: () => Promise<void>) => action(),
    // Waited for, so that a box is not handed back still showing the old role.
    onSuccess: reread,
    // Not waited for: the reason is shown and the controls come back even when reading again hangs.
    onError: () => { void reread(); },
  });
  // fallback is a whole sentence, so it follows the cause instead of being glued to it.
  const attempt = async (action: () => Promise<void>, fallback: string) => {
    setError(null);
    try {
      await change.mutateAsync(action);
    } catch (err) {
      setError(mayBeDone(err) ? MAY_BE_DONE : serverErrorMessage(err, fallback));
    }
  };
  return { attempt, error, busy: change.isPending, reread };
}
