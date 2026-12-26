import { Fragment, useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { cancelOrgInvite, removeOrgMember, updateOrgMemberRole, type OrgAction, type OrgMember, type PendingInvite } from '../../api/orgs';
import { serverErrorMessage } from '../../utils/serverError';
import { ConfirmModal } from '../../components/ui/ConfirmModal';
import { SkeletonTable } from '../../components/ui/Skeleton';
import { Alert } from '../../components/ui/v2/PageParts';
import { ErrorState } from '../../components/ui/v2/ErrorState';
import { MemberPolicies } from '../../components/iam/MemberPolicies';
import { InviteForm } from './InviteForm';
import { MemberPolicyChips } from './MemberPolicyChips';
import { PendingInvites } from './PendingInvites';
import { invitesKey, membersKey, useOrgInvites, useOrgMembers } from './useOrgMembers';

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

const TH = 'px-3 py-2.5 font-medium';

// Why a row has no Remove button for someone who may remove members.
function keptBecause(member: OrgMember, currentUserId: string | undefined, accountableId: string | undefined): string | null {
  if (member.userId === accountableId) return 'Accountable owner: cannot be removed until ownership is transferred.';
  if (member.userId === currentUserId) return 'You cannot remove yourself here.';
  return member.role === 'owner' ? 'Owners cannot be removed here.' : null;
}

// "custom" holds policies and no org-wide role, so there is no role to pick.
const CUSTOM_ROLE = 'custom';

// Users of the Access (IAM) board: people, their roles and policies, the invite form and the pending invites.
export function UsersSection({ orgId, currentUserId, can, showAccess, accountableId, accessRead = false }: Props) {
  const client = useQueryClient();
  const members = useOrgMembers(orgId);
  const invites = useOrgInvites(orgId);
  const [policiesOf, setPoliciesOf] = useState<string | null>(null);
  const [removing, setRemoving] = useState<OrgMember | null>(null);
  const [cancelling, setCancelling] = useState<PendingInvite | null>(null);
  const [error, setError] = useState<string | null>(null);

  const reread = () => client.invalidateQueries({ queryKey: membersKey(orgId) });
  const change = useMutation({
    mutationFn: (action: () => Promise<void>) => action(),
    onSuccess: reread,
  });
  const attempt = async (action: () => Promise<void>, fallback: string) => {
    setError(null);
    try {
      await change.mutateAsync(action);
    } catch (err) {
      setError(serverErrorMessage(err, fallback));
    }
  };
  const confirmRemove = async () => {
    if (!removing) return;
    const target = removing;
    setRemoving(null);
    await attempt(() => removeOrgMember(orgId, target.userId), 'The member was not removed');
  };

  const confirmCancel = async () => {
    if (!cancelling) return;
    const target = cancelling;
    setCancelling(null);
    await attempt(() => cancelOrgInvite(orgId, target.id), 'The invite was not cancelled');
    await client.invalidateQueries({ queryKey: invitesKey(orgId) });
  };

  const canRole = can('iam:UpdateMember');
  const canRemove = can('iam:RemoveMember');
  const columns = 3 + (showAccess ? 1 : 0);

  return (
    <section aria-label="Users" className="flex flex-col gap-3.5">
      <h2 className="text-[15px] font-semibold">Users</h2>
      {error && <Alert testId="org-action-error">{error}</Alert>}
      {accessRead && !canRemove && <p className="text-xs text-text-secondary">You do not have permission to remove members.</p>}
      {members.isLoading && <SkeletonTable rows={3} cols={4} />}
      {members.isError && <ErrorState title="Could not load the members" onRetry={() => { void members.refetch(); }}>{serverErrorMessage(members.error, 'Nothing was changed; try again in a moment.')}</ErrorState>}
      {members.data && (
        <div className="relative overflow-x-auto rounded-[10px] border border-border-primary">
          <table className="w-full min-w-[44rem] border-collapse text-[13px]">
            <thead>
              <tr className="bg-surface-card text-left text-text-secondary">
                <th className={TH}>User</th><th className={TH}>Role</th>
                {showAccess && <th className={TH}>Attached policies</th>}
                <th className={TH}><span className="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              {members.data.map((m) => {
                const custom = m.role === CUSTOM_ROLE;
                const editable = m.role !== 'owner' && !custom && m.userId !== currentUserId;
                const kept = keptBecause(m, currentUserId, accountableId);
                return (
                  <Fragment key={m.userId}>
                    <tr className="border-t border-border-primary align-top">
                      <td className="px-3 py-2.5"><b>{m.username}</b>{m.userId === currentUserId && <span className="text-text-secondary"> (you)</span>}<div className="text-xs text-text-secondary">{m.email}</div></td>
                      <td className="px-3 py-2.5">
                        {canRole && editable ? (
                          <select className="inp" aria-label={`Role for ${m.username}`} value={m.role} onChange={(e) => { const role = e.target.value; void attempt(() => updateOrgMemberRole(orgId, m.userId, role), 'The role was not changed'); }}>
                            <option value="admin">Admin</option><option value="developer">Developer</option><option value="viewer">Viewer</option>
                          </select>
                        ) : <span className="rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary">{custom ? 'Custom' : m.role}</span>}
                      </td>
                      {showAccess && <td className="px-3 py-2.5"><MemberPolicyChips orgId={orgId} userId={m.userId} /></td>}
                      <td className="whitespace-nowrap px-3 py-2.5 text-right">
                        {showAccess && (
                          <button type="button" className="btn !min-h-8 !px-2.5 !py-1" aria-expanded={policiesOf === m.userId} aria-label={`Edit policies for ${m.username}`}
                            onClick={() => setPoliciesOf(policiesOf === m.userId ? null : m.userId)}>Edit policies</button>
                        )}
                        {canRemove && !kept && (
                          <button type="button" className="btn ml-2 !min-h-8 !border-bad-border !px-2.5 !py-1 !text-bad-text" aria-label={`Remove ${m.username}`} onClick={() => setRemoving(m)}>Remove</button>
                        )}
                        {canRemove && kept && <span className="ml-2 inline-block max-w-[14rem] whitespace-normal text-left text-xs text-text-secondary">{kept}</span>}
                      </td>
                    </tr>
                    {showAccess && policiesOf === m.userId && (
                      <tr className="border-t border-border-primary bg-bg-secondary"><td colSpan={columns + 0}><MemberPolicies orgId={orgId} userId={m.userId} onChanged={() => { void reread(); }} /></td></tr>
                    )}
                  </Fragment>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {can('iam:InviteMember') && <InviteForm orgId={orgId} />}
      <PendingInvites invites={invites.data ?? []} onCancel={can('iam:InviteMember') ? setCancelling : undefined} />
      <ConfirmModal
        open={removing !== null}
        onClose={() => setRemoving(null)}
        onConfirm={() => { void confirmRemove(); }}
        title="Remove member"
        message={`Remove ${removing?.username ?? ''} from the organization? Their sign-in and own access keys stop working here at once. Secret keys and database passwords they may have copied keep working until you revoke the keys and reset the passwords.`}
        confirmLabel="Remove"
        destructive
      />
      <ConfirmModal
        open={cancelling !== null}
        onClose={() => setCancelling(null)}
        onConfirm={() => { void confirmCancel(); }}
        title="Cancel invite"
        message={`Cancel the invite for ${cancelling?.email ?? ''}? The link in it stops working at once.`}
        confirmLabel="Cancel invite"
        destructive
      />
    </section>
  );
}
