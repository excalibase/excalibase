import { useState } from 'react';
import { useParams } from 'react-router-dom';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { PageHeader } from '../../ui/v2/PageParts';
import { EndUserRoles } from '../../endusers/EndUserRoles';

// The project's end users: who signed up to its apps, the role each one's requests run as, and their account details.
// The server shows addresses to project admins only, so the search and the list wait for that role; everyone else gets the note.
// The control plane has no sign-in session list and no enable or disable switch, so this page offers neither.
export function AuthUsersV2() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const [search, setSearch] = useState('');
  const { canAdmin } = useProjectRole(projectId);
  return (
    <div className="space-y-4" data-testid="auth-users-page">
      <PageHeader
        title="Users"
        description="People who signed up to this project's apps."
        actions={canAdmin && (
          <input type="search" aria-label="Search users" placeholder="Search users" value={search} onChange={(event) => setSearch(event.target.value)}
            className="w-64 max-w-full rounded-lg border border-border-primary bg-bg-primary px-3 py-2 text-sm text-text-primary" />
        )}
      />
      <EndUserRoles projectId={projectId} filter={search} />
    </div>
  );
}
