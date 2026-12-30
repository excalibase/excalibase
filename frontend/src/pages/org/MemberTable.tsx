import { useState } from 'react';
import type { OrgMember } from '../../api/orgs';
import { MemberRow, type Viewer } from './MemberRow';
import { LowerOwnerConfirm } from './UsersConfirms';
import type { useMemberChange } from './useMemberChange';
import { useOwnerQuestion } from './useOwnerQuestion';

interface Props {
  readonly orgId: string;
  readonly members: readonly OrgMember[];
  readonly viewer: Omit<Viewer, 'isOwner' | 'members'>;
  readonly canRole: boolean;
  readonly canRemove: boolean;
  readonly showAccess: boolean;
  readonly change: ReturnType<typeof useMemberChange>;
  readonly onRemove: (member: OrgMember) => void;
}

const TH = 'px-3 py-2.5 font-medium';

export function MemberTable({ orgId, members, viewer, canRole, canRemove, showAccess, change, onRemove }: Props) {
  const [policiesOf, setPoliciesOf] = useState<string | null>(null);
  const owner = useOwnerQuestion(orgId, change);
  const isOwner = members.some((m) => m.userId === viewer.userId && m.role === 'owner');
  return (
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
          {members.map((m) => (
            <MemberRow
              key={m.userId} orgId={orgId} member={m} viewer={{ ...viewer, isOwner, members }} canRole={canRole} canRemove={canRemove} showAccess={showAccess}
              busy={change.busy} expanded={policiesOf === m.userId}
              onRole={(role) => owner.pickRole(m, role)}
              onHoldPolicy={(pick) => owner.holdPolicy(m, pick)}
              onRemove={() => onRemove(m)}
              onPolicies={() => setPoliciesOf(policiesOf === m.userId ? null : m.userId)}
              onPoliciesChanged={() => { void change.reread(); }}
            />
          ))}
        </tbody>
      </table>
      <LowerOwnerConfirm question={owner.question} showAccess={showAccess} onConfirm={owner.confirm} onClose={owner.close} />
    </div>
  );
}
