import { useRef, useState } from 'react';
import { useParams } from 'react-router-dom';
import { Loader2, Trash2 } from 'lucide-react';
import { useAuthUsers, useDeleteAuthUser, useUpdateAuthUser } from '../../../hooks/useAuthUsers';
import { useProjectRole } from '../../../hooks/useProjectRole';
import { serverErrorMessage } from '../../../utils/serverError';
import { formatInstant } from '../../../utils/instant';
import type { AuthUser } from '../../../types/authUsers';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { Alert, PageHeader, ReadOnlyNote } from '../../ui/v2/PageParts';
import { EndUserRoles } from '../../endusers/EndUserRoles';

const head = 'px-4 py-3 text-left text-xs font-medium text-text-secondary';

interface RowProps {
  readonly user: AuthUser;
  readonly canManage: boolean;
  readonly busy: boolean;
  readonly onToggle: (user: AuthUser) => void;
  readonly onDelete: (user: AuthUser) => void;
}

function UserRow({ user, canManage, busy, onToggle, onDelete }: RowProps) {
  const status = user.enabled ? 'Active' : 'Disabled';
  const tone = user.enabled ? 'text-green-400' : 'text-red-400';
  return (
    <tr className="border-t border-border-primary">
      <td className="px-4 py-3 font-medium text-text-primary">{user.email}</td>
      <td className="px-4 py-3 text-text-secondary">{user.full_name}</td>
      <td className="px-4 py-3 text-text-secondary">{user.role}</td>
      <td className="px-4 py-3">
        {canManage ? (
          <button type="button" disabled={busy} onClick={() => onToggle(user)} aria-label={`${user.enabled ? 'Disable' : 'Enable'} ${user.email}`} className={`text-xs ${tone}`}>
            {status}
          </button>
        ) : (
          <span className={`text-xs ${tone}`}>{status}</span>
        )}
      </td>
      <td className="px-4 py-3 text-xs text-text-tertiary">{user.last_login_at ? formatInstant(user.last_login_at) : 'Never'}</td>
      <td className="px-4 py-3 text-xs text-text-tertiary">{formatInstant(user.created_at, 'date')}</td>
      {canManage && (
        <td className="px-4 py-3 text-right">
          <button type="button" aria-label={`Delete ${user.email}`} onClick={() => onDelete(user)} className="rounded p-1 text-text-tertiary hover:text-red-400">
            <Trash2 className="h-4 w-4" aria-hidden="true" />
          </button>
        </td>
      )}
    </tr>
  );
}

function emptyMessage(search: string): string {
  return search ? 'No users match your search.' : 'No users have signed up yet.';
}

// The project's signed-up users: who they are, whether they can sign in, and (for an admin) switching or removing them.
export function AuthUsersV2() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const users = useAuthUsers(projectId);
  const updateUser = useUpdateAuthUser(projectId);
  const deleteUser = useDeleteAuthUser(projectId);
  const { canAdmin, isLoading: roleLoading } = useProjectRole(projectId);
  const [search, setSearch] = useState('');
  const [target, setTarget] = useState<AuthUser | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  // isPending only re-renders after the click, so a fast double click would send twice.
  const inFlight = useRef(false);

  const needle = search.toLowerCase();
  const shown = (users.data ?? []).filter((user) => user.email.toLowerCase().includes(needle) || user.full_name.toLowerCase().includes(needle));

  const toggle = (user: AuthUser) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setActionError(null);
    updateUser.mutate({ userId: user.id, enabled: !user.enabled }, {
      onError: (err) => setActionError(serverErrorMessage(err, 'The user was not updated')),
      onSettled: () => { inFlight.current = false; },
    });
  };

  const remove = () => {
    if (!target) return;
    setActionError(null);
    deleteUser.mutate(target.id, {
      onSuccess: () => setTarget(null),
      // The dialog closes so the reason is not hidden behind it.
      onError: (err) => {
        setTarget(null);
        setActionError(serverErrorMessage(err, 'The user was not deleted'));
      },
    });
  };

  return (
    <div className="space-y-4" data-testid="auth-users-page">
      <PageHeader
        title="Users"
        description="People who signed up to this project's apps."
        actions={
          <input type="search" aria-label="Search users" placeholder="Search users" value={search} onChange={(event) => setSearch(event.target.value)}
            className="w-64 max-w-full rounded-lg border border-border-primary bg-bg-primary px-3 py-2 text-sm text-text-primary" />
        }
      />
      {!roleLoading && !canAdmin && <ReadOnlyNote testId="auth-users-readonly">You can see users here. Enabling, disabling and deleting them needs the Admin role.</ReadOnlyNote>}
      {users.error && <Alert>{serverErrorMessage(users.error, 'The users could not be loaded')}</Alert>}
      {actionError && <Alert testId="auth-users-error">{actionError}</Alert>}
      {users.isPending && <Loader2 className="mx-auto h-6 w-6 animate-spin text-purple-400" aria-label="Loading users" />}
      {users.data && (
        <div className="overflow-x-auto rounded-lg border border-border-primary">
          <table className="w-full text-sm">
            <caption className="sr-only">Users of this project</caption>
            <thead className="bg-surface-card">
              <tr>
                {['Email', 'Name', 'Role', 'Status', 'Last sign-in', 'Created'].map((name) => <th key={name} scope="col" className={head}>{name}</th>)}
                {canAdmin && <th scope="col" className={head}><span className="sr-only">Actions</span></th>}
              </tr>
            </thead>
            <tbody>
              {shown.map((user) => (
                <UserRow key={user.id} user={user} canManage={canAdmin} busy={updateUser.isPending} onToggle={toggle} onDelete={setTarget} />
              ))}
              {shown.length === 0 && <tr><td colSpan={7} className="px-4 py-8 text-center text-sm text-text-tertiary">{emptyMessage(search)}</td></tr>}
            </tbody>
          </table>
        </div>
      )}
      <EndUserRoles projectId={projectId} />
      <ConfirmModal
        open={!!target}
        onClose={() => setTarget(null)}
        onConfirm={remove}
        title="Delete User"
        message={`Permanently delete "${target?.email}"? This will remove all their data and sessions.`}
        confirmText={target?.email}
        confirmLabel="Delete User"
        destructive
        loading={deleteUser.isPending}
      />
    </div>
  );
}
