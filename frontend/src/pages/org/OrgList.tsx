import { Link } from 'react-router-dom';
import type { Org } from '../../api/orgs';
import { Badge } from '../../components/ui/v2/Badge';
import { planLabel } from '../../hooks/useMemberOrgs';
import { useAuthStore } from '../../stores/auth-store';
import { AccountableOwner, LeaveOrg } from './LeaveOrg';
import { useOrgMembers } from './useOrgMembers';

// The list does not hold the members, so they are read for each organization the person is accountable for.
function ListedOwner({ orgId, userId }: { readonly orgId: string; readonly userId: string }) {
  return <AccountableOwner orgId={orgId} userId={userId} members={useOrgMembers(orgId).data} />;
}

// Each organization is a link to its page: name, slug, plan and, for the owner, a role badge. Beside it every member
// can leave, apart from the accountable owner.
export function OrgList({ orgs }: { readonly orgs: readonly Org[] }) {
  const userId = useAuthStore((s) => s.user?.id);
  return (
    <ul className="flex flex-col gap-2" aria-label="Organizations">
      {orgs.map((org) => (
        <li key={org.id} className="flex flex-wrap items-center gap-3 rounded-[10px] border border-border-primary bg-bg-secondary p-4 text-[13px] text-text-primary hover:border-border-secondary">
          <Link to={`/orgs/${org.id}`} className="flex min-w-0 flex-1 items-center gap-3">
            <span className="min-w-0 flex-1">
              <span className="block font-medium">{org.name}</span>
              <span className="block truncate text-text-tertiary">{org.slug}</span>
            </span>
            {org.role === 'owner' && <Badge tone="warn">Owner</Badge>}
            <Badge>{planLabel(org.tier)}</Badge>
          </Link>
          {userId && (org.ownerId === userId
            ? <span className="basis-full text-xs text-text-secondary sm:max-w-[12rem] sm:basis-auto"><ListedOwner orgId={org.id} userId={userId} /></span>
            : <LeaveOrg orgId={org.id} userId={userId} name={org.name} />)}
        </li>
      ))}
    </ul>
  );
}
