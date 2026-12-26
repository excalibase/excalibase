import { useState } from 'react';
import { useCreateRole, useDropRole, useRoles, useSetRolePassword } from '../../../../hooks/useSchema';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import type { DatabaseInstance } from '../../../../types';
import type { RoleInfo } from '../../../../types/schema';
import { useProjectGate } from '../../../../hooks/useProjectGate';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { headRow, tableClass, tableWrap, td, th } from '../sections';
import { ActionError, DropConfirm, EmptyView, Field, ListLoading, LoadFailed, ViewHead, dangerLink, formCard, linkButton, useSingleFlight } from './MoreParts';
import { RoleGate, RoleReason } from '../../../shared/RoleGate';

const yesNo = (value: boolean) => (value ? 'yes' : 'no');

function NewRoleForm({ projectId, onDone }: { readonly projectId: string; readonly onDone: () => void }) {
  const create = useCreateRole(projectId);
  const [name, setName] = useState('');
  const [password, setPassword] = useState('');
  const [login, setLogin] = useState(true);
  const once = useSingleFlight();
  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (!name.trim()) return;
    once((done) => create.mutate({ name: name.trim(), password: password || undefined, login }, { onSuccess: onDone, onSettled: done }));
  };
  return (
    <form onSubmit={submit} className={`${formCard} mb-3`} aria-label="New role">
      <Field id="role-name" label="Role name"><input id="role-name" className={INPUT_CLASS} value={name} placeholder="reporting" onChange={(e) => setName(e.target.value)} /></Field>
      <Field id="role-password" label="Password" hint="Optional; used when the role can log in.">
        <input id="role-password" type="password" autoComplete="new-password" className={INPUT_CLASS} value={password} onChange={(e) => setPassword(e.target.value)} />
      </Field>
      <label className="flex items-center gap-2 text-sm text-text-secondary"><input type="checkbox" checked={login} onChange={(e) => setLogin(e.target.checked)} />Can log in</label>
      <ActionError error={create.error} fallback="The role was not created" />
      <div className="flex gap-2">
        <button type="submit" className="pri" disabled={!name.trim() || create.isPending}>{create.isPending ? 'Creating…' : 'Create role'}</button>
        <button type="button" className="btn" onClick={onDone}>Cancel</button>
      </div>
    </form>
  );
}

// A role the customer made and can sign in with; the server refuses the rest.
const hasOwnPassword = (role: RoleInfo) => role.login && !role.superuser && !role.protected;

// Mounted per role, so the password and any refusal are gone when it closes.
function ChangePasswordDialog({ projectId, name, onClose }: { readonly projectId: string; readonly name: string; readonly onClose: () => void }) {
  const change = useSetRolePassword(projectId);
  const [password, setPassword] = useState('');
  const once = useSingleFlight();
  const confirm = () => once((done) => change.mutate({ name, password }, { onSuccess: onClose, onSettled: done }));
  return (
    <ConfirmModal open onClose={onClose} onConfirm={confirm} title="Change password" confirmLabel="Change password" confirmDisabled={!password} loading={change.isPending}
      message={`Set a new password for the role "${name}". Programs using the old password can no longer sign in. Connections already open stay open.`}>
      <Field id="role-new-password" label="New password">
        <input id="role-new-password" type="password" autoComplete="new-password" className={INPUT_CLASS} value={password} onChange={(e) => setPassword(e.target.value)} />
      </Field>
      <ActionError error={change.error} fallback="The password was not changed" />
    </ConfirmModal>
  );
}

export function RolesView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const roles = useRoles(projectId);
  const drop = useDropRole(projectId);
  const [creating, setCreating] = useState(false);
  const [dropping, setDropping] = useState<string | null>(null);
  const [changing, setChanging] = useState<string | null>(null);
  // Why the button is off, on the button: a developer may do everything else on this page.
  const whyNoPasswordChange = useProjectGate(projectId, 'admin', "changing a role's password").reason;
  const once = useSingleFlight();
  const confirmDrop = () => dropping && once((done) => drop.mutate(dropping, { onSuccess: () => setDropping(null), onSettled: done }));

  if (roles.isPending) return <ListLoading />;
  if (roles.isError) return <LoadFailed what="roles" error={roles.error} onRetry={() => { void roles.refetch(); }} />;
  return (
    <div data-testid="roles-page">
      <ViewHead title="Roles" description="The logins of this database and what they may do." action={<RoleGate projectId={projectId} need="developer" what="changing roles" quiet><button type="button" className="pri" disabled={creating} onClick={() => setCreating(true)}>New role</button></RoleGate>} />
      <RoleReason projectId={projectId} need="developer" what="changing roles" />
      {creating && <NewRoleForm projectId={projectId} onDone={() => setCreating(false)} />}
      {roles.data.length === 0 ? <EmptyView title="No roles found" /> : (
        <div className={tableWrap}>
          <table className={tableClass}>
            <thead><tr className={headRow}>{['Name', 'Login', 'Superuser', 'Create DB', 'Create role', 'Connections'].map((h) => <th key={h} className={th}>{h}</th>)}<th className={th}><span className="sr-only">Actions</span></th></tr></thead>
            <tbody>
              {roles.data.map((r) => (
                <tr key={r.name} data-testid={`role-row-${r.name}`}>
                  <td className={`${td} font-medium text-text-primary`}>{r.name}</td>
                  <td className={td}>{yesNo(r.login)}</td>
                  <td className={`${td} ${r.superuser ? 'text-warn-text' : ''}`}>{yesNo(r.superuser)}</td>
                  <td className={td}>{yesNo(r.createDb)}</td>
                  <td className={td}>{yesNo(r.createRole)}</td>
                  <td className={`${td} text-text-secondary`}>{r.connLimit === -1 ? 'unlimited' : String(r.connLimit)}</td>
                  <td className={`${td} whitespace-nowrap text-right`}>{hasOwnPassword(r) && <RoleGate projectId={projectId} need="admin" what="changing a role's password" quiet><button type="button" className={`${linkButton} mr-3 disabled:opacity-50`} title={whyNoPasswordChange ?? undefined} aria-label={`Change password of role ${r.name}`} onClick={() => setChanging(r.name)}>Change password</button></RoleGate>}{!r.superuser && !r.protected && <RoleGate projectId={projectId} need="developer" what="changing roles" quiet><button type="button" className={dangerLink} aria-label={`Drop role ${r.name}`} onClick={() => setDropping(r.name)}>Drop</button></RoleGate>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {changing !== null && <ChangePasswordDialog projectId={projectId} name={changing} onClose={() => setChanging(null)} />}
      <DropConfirm open={dropping !== null} title="Drop role" confirmLabel="Drop role" message={`Drop the role "${dropping}"? Anything that logs in as it stops working. This cannot be undone.`}
        pending={drop.isPending} error={drop.error} reset={drop.reset} onConfirm={confirmDrop} onClose={() => setDropping(null)} />
    </div>
  );
}
