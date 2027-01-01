import { Fragment } from 'react';
import type { OrgMember } from '../../api/orgs';
import { MemberPolicies } from '../../components/iam/MemberPolicies';
import { AccountableOwner, LeaveOrg } from './LeaveOrg';
import { MemberPolicyChips } from './MemberPolicyChips';
import type { PolicyPick } from '../../components/iam/AttachmentsPanel';

const OWNER = 'owner';
// "custom" holds policies and no org-wide role, so there is no role to pick.
const CUSTOM_ROLE = 'custom';

export interface Viewer {
  readonly userId: string | undefined;
  // Only an Owner changes or removes an Owner.
  readonly isOwner: boolean;
  // The org's accountable owner, who hands the organization over before anyone changes or removes them.
  readonly accountableId: string | undefined;
  readonly members: readonly OrgMember[];
}

// Why a row has no Remove button for someone who may remove members. The server refuses the same cases.
function keptBecause(member: OrgMember, viewer: Viewer): string | null {
  if (member.userId === viewer.accountableId) return 'Accountable owner: hand the organization over first.';
  return member.role === OWNER && !viewer.isOwner ? 'Only an owner can change or remove an owner.' : null;
}

// An Owner whose role box, Attach and Detach are off for this viewer. The server refuses these cases; on the
// accountable owner's row it would still take a policy that leaves them Owner, which gives nothing. An accountable
// owner the list does not call an Owner can still be raised.
const isLocked = (member: OrgMember, viewer: Viewer): boolean => member.role === OWNER && keptBecause(member, viewer) !== null;

function mayPickRole(member: OrgMember, viewer: Viewer): boolean {
  if (member.role === CUSTOM_ROLE || member.userId === viewer.userId) return false;
  return !isLocked(member, viewer);
}

interface Props {
  readonly orgId: string;
  readonly member: OrgMember;
  readonly viewer: Viewer;
  readonly canRole: boolean;
  readonly canRemove: boolean;
  readonly showAccess: boolean;
  // A change is on its way: nothing else is sent until it is answered.
  readonly busy: boolean;
  readonly expanded: boolean;
  readonly onRole: (role: string) => void;
  // True when the pick under Edit policies is held back for a question.
  readonly onHoldPolicy: (pick: PolicyPick) => boolean;
  readonly onRemove: () => void;
  readonly onPolicies: () => void;
  readonly onPoliciesChanged: () => void;
}

function RoleCell({ member, viewer, canRole, busy, onRole }: Props) {
  if (!canRole || !mayPickRole(member, viewer)) {
    const label = member.role === CUSTOM_ROLE ? 'Custom' : member.role;
    return <span className="rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary">{label}</span>;
  }
  return (
    <select className="inp" aria-label={`Role for ${member.username}`} value={member.role} disabled={busy} onChange={(e) => onRole(e.target.value)}>
      {/* Shown for an Owner's row; ownership is given by a handover, never from this box. */}
      {member.role === OWNER && <option value={OWNER} disabled>Owner</option>}
      <option value="admin">Admin</option><option value="developer">Developer</option><option value="viewer">Viewer</option>
    </select>
  );
}

function ActionsCell({ member, viewer, canRemove, showAccess, busy, expanded, onRemove, onPolicies }: Props) {
  const kept = keptBecause(member, viewer);
  const own = member.userId === viewer.userId;
  const verb = isLocked(member, viewer) ? 'View' : 'Edit';
  return (
    <>
      {showAccess && (
        <button type="button" className="btn !min-h-8 !px-2.5 !py-1" aria-expanded={expanded} aria-label={`${verb} policies for ${member.username}`} onClick={onPolicies}>{verb} policies</button>
      )}
      {canRemove && !kept && !own && (
        <button type="button" className="btn ml-2 !min-h-8 !border-bad-border !px-2.5 !py-1 !text-bad-text" aria-label={`Remove ${member.username}`} disabled={busy} onClick={onRemove}>Remove</button>
      )}
      {/* One's own row: every member may leave, whatever they may do to others. */}
      {own && !kept && <span className="ml-2"><LeaveOrg orgId={member.orgId} userId={member.userId} /></span>}
      {(canRemove || own || showAccess) && kept && <span className="ml-2 inline-block max-w-[14rem] whitespace-normal text-left text-xs text-text-secondary">{own && member.userId === viewer.accountableId ? <AccountableOwner orgId={member.orgId} userId={member.userId} members={viewer.members} /> : kept}</span>}
    </>
  );
}

export function MemberRow(props: Props) {
  const { orgId, member, viewer, showAccess, expanded, busy, onHoldPolicy, onPoliciesChanged } = props;
  return (
    <Fragment>
      <tr className="border-t border-border-primary align-top">
        <td className="px-3 py-2.5"><b>{member.username}</b>{member.userId === viewer.userId && <span className="text-text-secondary"> (you)</span>}<div className="text-xs text-text-secondary">{member.email}</div></td>
        <td className="px-3 py-2.5"><RoleCell {...props} /></td>
        {showAccess && <td className="px-3 py-2.5"><MemberPolicyChips orgId={orgId} userId={member.userId} /></td>}
        <td className="whitespace-nowrap px-3 py-2.5 text-right"><ActionsCell {...props} /></td>
      </tr>
      {showAccess && expanded && (
        <tr className="border-t border-border-primary bg-bg-secondary"><td colSpan={4}><MemberPolicies orgId={orgId} userId={member.userId} seenRole={member.role} readOnly={isLocked(member, viewer)} ownerChanges={viewer.isOwner} busy={busy} hold={onHoldPolicy} onChanged={onPoliciesChanged} /></td></tr>
      )}
    </Fragment>
  );
}
