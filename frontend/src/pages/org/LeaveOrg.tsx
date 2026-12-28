import { useState } from 'react';
import { createPortal } from 'react-dom';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate } from 'react-router-dom';
import { listMyOrgs, removeOrgMember, type OrgMember } from '../../api/orgs';
import { ConfirmModal } from '../../components/ui/ConfirmModal';
import { useOrgLifecycle } from '../../hooks/useDeploymentMode';
import { timedOut } from '../../utils/requestTimeout';
import { serverErrorMessage } from '../../utils/serverError';
import { mayBeDone } from './useMemberChange';
import { Points } from './UsersConfirms';

const STILL_LISTED = 'No clear answer came back and you are still listed as a member. Wait a moment and look again before you try.';
const UNKNOWN = 'No clear answer came back. You may have left: reload the page before you try again.';
// The page cannot know whether either holds for this person, so it is said to everybody.
const REFUSED_IF = 'A deny policy that limits you means an Owner has to remove you. A suspended organization cannot be left: contact support.';

const LINK = 'text-purple-400 hover:underline';

// Shown to the accountable owner in place of Leave: what they can do depends on whether anyone else is a member.
// A pending invite is not a member. A list that is not read, or has nobody in it, says neither.
export function AccountableOwner({ orgId, userId, members }: { readonly orgId: string; readonly userId: string; readonly members: readonly OrgMember[] | undefined }) {
  // Only a cloud install lets an organization be deleted.
  const { offered: mayDelete } = useOrgLifecycle();
  const page = `/orgs/${orgId}?tab=`;
  if (!members?.length) return <>Accountable owner: you cannot leave. <Link to={`${page}members`} className={LINK}>See its members</Link>.</>;
  if (members.some((m) => m.userId !== userId)) {
    return <>Accountable owner: <Link to="/account#delete-account" className={LINK}>hand the organization over</Link> first.</>;
  }
  return (
    <>
      Accountable owner, and the only member. <Link to={`${page}members`} className={LINK}>Invite somebody</Link> and hand the organization over once they join
      {mayDelete && <>, or <Link to={`${page}settings`} className={LINK}>delete it in its settings</Link></>}.
    </>
  );
}

// Leaving is removing oneself. A failure is checked against the list of one's organizations: after a lost answer,
// or a second try from another tab, the person has left already and there is nothing to report.
async function leave(orgId: string, userId: string) {
  try {
    await removeOrgMember(orgId, userId);
  } catch (err) {
    const mine = await listMyOrgs().catch(() => null);
    if (mine && !mine.some((o) => o.id === orgId)) return;
    if (!mayBeDone(err) && !timedOut(err)) throw new Error(serverErrorMessage(err, 'You have not left the organization.'), { cause: err });
    throw new Error(mine ? STILL_LISTED : UNKNOWN, { cause: err });
  }
}

interface Props {
  readonly orgId: string;
  readonly userId: string;
  // Named where the page lists several organizations.
  readonly name?: string;
}

export function LeaveOrg({ orgId, userId, name }: Props) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const [asking, setAsking] = useState(false);
  const leaving = useMutation({
    mutationFn: () => leave(orgId, userId),
    // Away first, then everything read is dropped, so nothing of the organization stays on screen or in memory.
    onSuccess: () => {
      navigate('/orgs', { state: { leftOrg: name ?? 'the organization' } });
      void client.resetQueries();
    },
  });
  const label = name ? `Leave organization ${name}` : 'Leave organization';
  return (
    <span className="inline-flex flex-col items-end gap-1">
      <button type="button" className="btn !min-h-8 !border-bad-border !px-2.5 !py-1 !text-bad-text" aria-label={label} disabled={leaving.isPending} onClick={() => setAsking(true)}>
        {leaving.isPending ? 'Leaving…' : 'Leave organization'}
      </button>
      {leaving.error && <span role="alert" className="max-w-[18rem] whitespace-normal text-right text-xs text-bad-text">{leaving.error.message}</span>}
      {/* Outside the table cell or list row, whose text styles the question must not take. */}
      {createPortal(
        <ConfirmModal
          open={asking}
          onClose={() => setAsking(false)}
          onConfirm={() => { setAsking(false); leaving.mutate(); }}
          title="Leave organization"
          message={`Leave ${name ?? 'the organization'}? Your sign-in and own access keys stop working here at once. Secret keys and database passwords you may have copied keep working until somebody revokes the keys and resets the passwords.`}
          confirmLabel="Leave"
          destructive
          focusCancel
        >
          <Points items={['Invites you sent will end.', 'Service account keys you made will be revoked if the account has any access here.', REFUSED_IF]} />
        </ConfirmModal>,
        document.body,
      )}
    </span>
  );
}
