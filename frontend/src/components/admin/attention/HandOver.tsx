import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { toast } from 'sonner';
import { getHandOverChoice, handOverStuckOrg, type HandOverChoice } from '../../../api/adminConsole';
import { serverErrorMessage } from '../../../utils/serverError';

type Taker = HandOverChoice['people'][number];

const BUTTON = 'rounded border border-border-primary px-2 py-0.5 text-xs hover:bg-surface-hover disabled:opacity-50 focus-visible:outline focus-visible:outline-2 focus-visible:outline-accent-primary';
const ROLE = { owner: 'Owner', admin: 'Admin' } as const;

interface HandOverProps {
  readonly userId: string;
  readonly orgId: string;
  readonly orgName: string;
}

// Staff hand an organization that blocks an account deletion to somebody in it: open, pick, confirm.
export function HandOver({ userId, orgId, orgName }: HandOverProps) {
  const [open, setOpen] = useState(false);
  if (!open) {
    return <button type="button" className={`${BUTTON} mt-1`} onClick={() => setOpen(true)}>Hand over {orgName}</button>;
  }
  return <Choice userId={userId} orgId={orgId} orgName={orgName} onClose={() => setOpen(false)} />;
}

function Choice({ userId, orgId, orgName, onClose }: HandOverProps & { readonly onClose: () => void }) {
  const [taker, setTaker] = useState<Taker>();
  // Set in the click itself: the mutation says it is pending only a moment later, and a second click would send again.
  const [sending, setSending] = useState(false);
  const client = useQueryClient();
  const choice = useQuery({ queryKey: ['admin', 'console', 'hand-over', userId, orgId], queryFn: () => getHandOverChoice(userId, orgId), retry: false, gcTime: 0 });
  const handOver = useMutation({
    mutationFn: (to: Taker) => handOverStuckOrg(userId, orgId, to.userId),
    onSettled: () => setSending(false),
    onSuccess: (_, to) => {
      toast.success(`${to.email} now owns ${orgName}`);
      onClose();
      void client.invalidateQueries({ queryKey: ['admin', 'console', 'attention'] });
    },
  });
  const failure = choice.error ?? handOver.error;
  const people = choice.data?.people ?? [];
  return (
    <div className="mt-1 space-y-1 rounded border border-border-primary p-2 text-xs">
      {choice.isLoading && <p className="text-text-tertiary">Loading…</p>}
      {choice.data && people.length === 0 && <p>Nobody in {orgName} is an Owner or Admin who can take it.</p>}
      {choice.data && people.length > 0 && (
        <>
          <p className="text-text-secondary">Plan {choice.data.plan} stays with {orgName}; nothing is charged. Projects the deletion stopped come back paused.</p>
          {people.map((person) => (
            <button key={person.userId} type="button" className={`${BUTTON} block w-full break-all text-left`} aria-pressed={taker?.userId === person.userId} disabled={sending} onClick={() => setTaker(person)}>
              {person.email} ({ROLE[person.role]})
            </button>
          ))}
        </>
      )}
      {failure && <p role="alert" className="text-bad-text">{serverErrorMessage(failure, 'Could not be done')}</p>}
      <div className="flex flex-wrap gap-2">
        {taker && (
          <button type="button" className={`${BUTTON} font-medium [overflow-wrap:anywhere]`} disabled={sending} onClick={() => { setSending(true); handOver.mutate(taker); }}>
            Make {taker.email} the owner
          </button>
        )}
        <button type="button" className={BUTTON} disabled={sending} onClick={onClose}>Cancel</button>
      </div>
    </div>
  );
}
