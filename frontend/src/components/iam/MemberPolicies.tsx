import { attachMemberPolicy, detachMemberPolicy, listMemberPolicies, type Attachment } from '../../api/iam';
import { AttachmentsPanel, type PanelProps } from './AttachmentsPanel';
import { usePolicies } from './usePolicies';

// The policies one member holds, under the member's row.
type Props = Readonly<{ orgId: string; userId: string; seenRole: string; onChanged?: () => void }> & Pick<PanelProps, 'busy' | 'hold' | 'readOnly' | 'ownerChanges'>;

// The list calls a person with a deny custom whatever they hold for the whole organization, so that is named too.
function seenBy(role: string, held: readonly Attachment[]): string {
  if (role !== 'custom') return role;
  return `custom:${held.find((one) => one.managed && one.scope === '*')?.policy ?? ''}`;
}

export function MemberPolicies({ orgId, userId, seenRole, readOnly, ownerChanges, busy, hold, onChanged }: Props) {
  const policies = usePolicies(orgId);
  return (
    <div className="p-3">
      <AttachmentsPanel
        orgId={orgId}
        onChanged={onChanged}
        readOnly={readOnly}
        ownerChanges={ownerChanges}
        busy={busy}
        hold={hold}
        queryKey={['iam-member-policies', orgId, userId]}
        policies={policies.data ?? []}
        load={() => listMemberPolicies(orgId, userId)}
        attach={(change, held) => attachMemberPolicy(orgId, userId, change, seenBy(seenRole, held))}
        detach={(change, held) => detachMemberPolicy(orgId, userId, change, seenBy(seenRole, held))}
      />
    </div>
  );
}
