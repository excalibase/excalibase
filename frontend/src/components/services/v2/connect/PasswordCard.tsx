import { Link } from 'react-router-dom';
import { ResetPasswordButton } from '../../../ResetPasswordButton';
import { ConnectCard, Note } from './ConnectCard';
import { useProjectGate } from '../../../../hooks/useProjectGate';

export function PasswordCard({ projectId }: { readonly projectId: string }) {
  const mayAddUser = useProjectGate(projectId, 'developer', 'adding a database user').allowed;
  return (
    <ConnectCard title="Password">
      <p className="text-text-tertiary">Shown once when the database was created, with a CSV download. We never show it again.</p>
      <div className="flex flex-wrap items-center gap-2">
        <ResetPasswordButton projectId={projectId} />
        {mayAddUser && <Link to={`/project/${projectId}/database/roles`} className="btn">Add a database user</Link>}
      </div>
      <Note>Resetting breaks clients using the old password.</Note>
    </ConnectCard>
  );
}
