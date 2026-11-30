import { useParams } from 'react-router-dom';
import { EndUserRoles } from '../components/endusers/EndUserRoles';

// The project's end users, as excalibase-auth stores them. The control plane offers no sign-in session list and no
// enable or disable switch, so this page offers neither.
export function AuthUsersPage() {
  const { projectId } = useParams<{ projectId: string }>();
  return (
    <div data-testid="auth-users-page">
      <h3 className="mb-1 text-lg font-semibold text-text-primary">Auth Users</h3>
      <EndUserRoles projectId={projectId || ''} />
    </div>
  );
}
