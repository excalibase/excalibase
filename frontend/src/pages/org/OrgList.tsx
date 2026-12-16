import { Link } from 'react-router-dom';
import type { Org } from '../../api/orgs';
import { Badge } from '../../components/ui/v2/Badge';
import { planLabel } from '../../hooks/useMemberOrgs';

// Each organization is a link to its page: name, slug, plan and, for the owner, a role badge.
export function OrgList({ orgs }: { readonly orgs: readonly Org[] }) {
  return (
    <ul className="flex flex-col gap-2" aria-label="Organizations">
      {orgs.map((org) => (
        <li key={org.id}>
          <Link to={`/orgs/${org.id}`} className="flex items-center gap-3 rounded-[10px] border border-border-primary bg-bg-secondary p-4 text-[13px] text-text-primary hover:border-border-secondary">
            <span className="min-w-0 flex-1">
              <span className="block font-medium">{org.name}</span>
              <span className="block truncate text-text-tertiary">{org.slug}</span>
            </span>
            {org.role === 'owner' && <Badge tone="warn">Owner</Badge>}
            <Badge>{planLabel(org.tier)}</Badge>
          </Link>
        </li>
      ))}
    </ul>
  );
}
