import { useState } from 'react';
import { updateOrgMemberRole, type OrgMember } from '../../api/orgs';
import { MemberRow, type Viewer } from './MemberRow';
import type { useMemberChange } from './useMemberChange';

interface Props {
  readonly orgId: string;
  readonly members: readonly OrgMember[];
  readonly viewer: Omit<Viewer, 'isOwner'>;
  readonly canRole: boolean;
  readonly canRemove: boolean;
  readonly showAccess: boolean;
  readonly change: ReturnType<typeof useMemberChange>;
  readonly onRemove: (member: OrgMember) => void;
}

const TH = 'px-3 py-2.5 font-medium';

export function MemberTable({ orgId, members, viewer, canRole, canRemove, showAccess, change, onRemove }: Props) {
  const [policiesOf, setPoliciesOf] = useState<string | null>(null);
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
              key={m.userId} orgId={orgId} member={m} viewer={{ ...viewer, isOwner }} canRole={canRole} canRemove={canRemove} showAccess={showAccess}
              busy={change.busy} expanded={policiesOf === m.userId}
              onRole={(role) => { void change.attempt(() => updateOrgMemberRole(orgId, m.userId, role), 'The role was not changed.'); }}
              onRemove={() => onRemove(m)}
              onPolicies={() => setPoliciesOf(policiesOf === m.userId ? null : m.userId)}
              onPoliciesChanged={() => { void change.reread(); }}
            />
          ))}
        </tbody>
      </table>
    </div>
  );
}
