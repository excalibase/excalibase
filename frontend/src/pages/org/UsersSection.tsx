import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { cancelOrgInvite, removeOrgMember, type OrgAction, type OrgMember, type PendingInvite } from '../../api/orgs';
import { serverErrorMessage } from '../../utils/serverError';
import { SkeletonTable } from '../../components/ui/Skeleton';
import { Alert } from '../../components/ui/v2/PageParts';
import { ErrorState } from '../../components/ui/v2/ErrorState';
import { InviteForm } from './InviteForm';
import { MemberTable } from './MemberTable';
import { PendingInvites } from './PendingInvites';
import { UsersConfirms } from './UsersConfirms';
import { useMemberChange } from './useMemberChange';
import { invitesKey, useOrgInvites, useOrgMembers } from './useOrgMembers';

interface Props {
  readonly orgId: string;
  readonly currentUserId: string | undefined;
  readonly can: (action: OrgAction) => boolean;
  // The server has said what the caller may do.
  readonly accessRead?: boolean;
  // The caller may read and attach policies (iam on, Admin or Owner).
  readonly showAccess: boolean;
  // The org's accountable owner, who transfers ownership before they can be removed.
  readonly accountableId?: string;
}

// Users of the Access (IAM) board: people, their roles and policies, the invite form and the pending invites.
export function UsersSection({ orgId, currentUserId, can, showAccess, accountableId, accessRead = false }: Props) {
  const client = useQueryClient();
  const members = useOrgMembers(orgId);
  const invites = useOrgInvites(orgId);
  const change = useMemberChange(orgId);
  const [removing, setRemoving] = useState<OrgMember | null>(null);
  const [cancelling, setCancelling] = useState<PendingInvite | null>(null);

  const confirmRemove = async () => {
    if (!removing) return;
    const target = removing;
    setRemoving(null);
    await change.attempt(() => removeOrgMember(orgId, target.userId, target.role), 'The member was not removed.');
  };
  const confirmCancel = async () => {
    if (!cancelling) return;
    const target = cancelling;
    setCancelling(null);
    await change.attempt(() => cancelOrgInvite(orgId, target.id), 'The invite was not cancelled');
    await client.invalidateQueries({ queryKey: invitesKey(orgId) });
  };
  const canRemove = can('iam:RemoveMember');

  return (
    <section aria-label="Users" className="flex flex-col gap-3.5">
      <h2 className="text-[15px] font-semibold">Users</h2>
      {change.error && <Alert testId="org-action-error">{change.error}</Alert>}
      {accessRead && !canRemove && <p className="text-xs text-text-secondary">You do not have permission to remove members.</p>}
      {members.isLoading && <SkeletonTable rows={3} cols={4} />}
      {members.isError && <ErrorState title="Could not load the members" onRetry={() => { void members.refetch(); }}>{serverErrorMessage(members.error, 'Nothing was changed; try again in a moment.')}</ErrorState>}
      {members.data && (
        <MemberTable orgId={orgId} members={members.data} viewer={{ userId: currentUserId, accountableId }} canRole={can('iam:UpdateMember')}
          canRemove={canRemove} showAccess={showAccess} change={change} onRemove={setRemoving} />
      )}
      {can('iam:InviteMember') && <InviteForm orgId={orgId} />}
      <PendingInvites invites={invites.data ?? []} onCancel={can('iam:InviteMember') ? setCancelling : undefined} />
      <UsersConfirms removing={removing} cancelling={cancelling} onRemove={() => { void confirmRemove(); }} onCancelInvite={() => { void confirmCancel(); }}
        onCloseRemove={() => setRemoving(null)} onCloseCancel={() => setCancelling(null)} />
    </section>
  );
}
