import { useQuery } from '@tanstack/react-query';
import { listMemberPolicies } from '../../api/iam';
import { usePolicies } from '../../components/iam/usePolicies';

// The policies a person holds, as chips. The query key is the one the attach panel uses, so an attach or a detach there shows here.
export function MemberPolicyChips({ orgId, userId }: { readonly orgId: string; readonly userId: string }) {
  const held = useQuery({ queryKey: ['iam-member-policies', orgId, userId], queryFn: () => listMemberPolicies(orgId, userId) });
  const policies = usePolicies(orgId);
  if (held.isError) return <span className="text-xs text-bad-text">Could not load</span>;
  if (!held.data) return <span className="text-xs text-text-secondary">…</span>;
  if (held.data.length === 0) return <span className="text-xs text-text-secondary">None</span>;
  const nameOf = (id: string) => policies.data?.find((p) => p.id === id)?.name ?? id;
  return (
    <span className="flex flex-wrap gap-1">
      {held.data.map((one) => (
        <span key={`${one.policy}@${one.scope}`} className="rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary">
          {nameOf(one.policy)}{one.scope === '*' ? '' : ` (${one.scope})`}{one.denyBearing ? ' · deny' : ''}
        </span>
      ))}
    </span>
  );
}
