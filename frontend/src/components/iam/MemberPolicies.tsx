import { attachMemberPolicy, detachMemberPolicy, listMemberPolicies } from '../../api/iam';
import { AttachmentsPanel, type PanelProps } from './AttachmentsPanel';
import { usePolicies } from './usePolicies';

// The policies one member holds, under the member's row.
type Props = Readonly<{ orgId: string; userId: string; onChanged?: () => void }> & Pick<PanelProps, 'busy' | 'hold'>;

export function MemberPolicies({ orgId, userId, busy, hold, onChanged }: Props) {
  const policies = usePolicies(orgId);
  return (
    <div className="p-3">
      <AttachmentsPanel
        orgId={orgId}
        onChanged={onChanged}
        busy={busy}
        hold={hold}
        queryKey={['iam-member-policies', orgId, userId]}
        policies={policies.data ?? []}
        load={() => listMemberPolicies(orgId, userId)}
        attach={(change) => attachMemberPolicy(orgId, userId, change)}
        detach={(change) => detachMemberPolicy(orgId, userId, change)}
      />
    </div>
  );
}
