import { useState } from 'react';
import { useCreateRole, useDropRole, useRoles } from '../../../../hooks/useSchema';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import type { DatabaseInstance } from '../../../../types';
import { headRow, tableClass, tableWrap, td, th } from '../sections';
import { ActionError, DropConfirm, EmptyView, Field, ListLoading, LoadFailed, ViewHead, dangerLink, formCard, useSingleFlight } from './MoreParts';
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

export function RolesView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const roles = useRoles(projectId);
  const drop = useDropRole(projectId);
  const [creating, setCreating] = useState(false);
  const [dropping, setDropping] = useState<string | null>(null);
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
                  <td className={`${td} text-right`}>{!r.superuser && !r.protected && <RoleGate projectId={projectId} need="developer" what="changing roles" quiet><button type="button" className={dangerLink} aria-label={`Drop role ${r.name}`} onClick={() => setDropping(r.name)}>Drop</button></RoleGate>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <DropConfirm open={dropping !== null} title="Drop role" confirmLabel="Drop role" message={`Drop the role "${dropping}"? Anything that logs in as it stops working. This cannot be undone.`}
        pending={drop.isPending} error={drop.error} reset={drop.reset} onConfirm={confirmDrop} onClose={() => setDropping(null)} />
    </div>
  );
}
