import { useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { serverErrorMessage } from '../../utils/serverError';
import { membersKey } from './useOrgMembers';

// Sends one change to the organization's people and says why it failed. However it ends, the page reads again who is
// there, who is accountable and what the viewer may do: a refusal or a lost answer means what is shown may be old.
export function useMemberChange(orgId: string) {
  const client = useQueryClient();
  const [error, setError] = useState<string | null>(null);
  const reread = () => Promise.all([membersKey(orgId), ['org', orgId], ['org-access', orgId]].map((queryKey) => client.invalidateQueries({ queryKey })));
  const change = useMutation({
    mutationFn: (action: () => Promise<void>) => action(),
    onSettled: reread,
  });
  // fallback is a whole sentence, so a lost answer is not also told that nothing changed.
  const attempt = async (action: () => Promise<void>, fallback: string) => {
    setError(null);
    try {
      await change.mutateAsync(action);
    } catch (err) {
      setError(serverErrorMessage(err, fallback));
    }
  };
  return { attempt, error, busy: change.isPending, reread };
}
