import { attachMemberPolicy, detachMemberPolicy, listMemberPolicies } from '../../api/iam';
import { AttachmentsPanel } from './AttachmentsPanel';
import { usePolicies } from './usePolicies';

// The policies one member holds, under the member's row.
export function MemberPolicies({ orgId, userId, onChanged }: Readonly<{ orgId: string; userId: string; onChanged?: () => void }>) {
  const policies = usePolicies(orgId);
  return (
    <div className="p-3">
      <AttachmentsPanel
        orgId={orgId}
        onChanged={onChanged}
        queryKey={['iam-member-policies', orgId, userId]}
        policies={policies.data ?? []}
        load={() => listMemberPolicies(orgId, userId)}
        attach={(change) => attachMemberPolicy(orgId, userId, change)}
        detach={(change) => detachMemberPolicy(orgId, userId, change)}
      />
    </div>
  );
}
