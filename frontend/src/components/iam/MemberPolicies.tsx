import { attachMemberPolicy, detachMemberPolicy, listMemberPolicies } from '../../api/iam';
import { AttachmentsPanel } from './AttachmentsPanel';
import { usePolicies } from './usePolicies';

// The policies one member holds, under the member's row.
export function MemberPolicies({ orgId, userId }: Readonly<{ orgId: string; userId: string }>) {
  const policies = usePolicies(orgId);
  return (
    <div className="mt-2 ml-11 p-3 bg-bg-secondary rounded-lg">
      <AttachmentsPanel
        queryKey={['iam-member-policies', orgId, userId]}
        policies={policies.data ?? []}
        load={() => listMemberPolicies(orgId, userId)}
        attach={(change) => attachMemberPolicy(orgId, userId, change)}
        detach={(change) => detachMemberPolicy(orgId, userId, change)}
      />
    </div>
  );
}
