import { useState } from 'react';
import { MONGO_USERNAME_PATTERN, ROLE_LABELS, useCreateMongoUser, useDeleteMongoUser, useMongoUsers, useRotateMongoUser, type MongoUserCredential, type MongoUserRole } from '../../../../api/mongoUsers';
import { useProjectEndpoint } from '../../../../api/projectEndpoint';
import { useHoldSecret } from '../../../../hooks/useHoldSecret';
import { useHostsApps } from '../../../../hooks/useHostsApps';
import { serverErrorMessage } from '../../../../utils/serverError';
import { formatInstant } from '../../../../utils/instant';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import type { DatabaseInstance } from '../../../../types';
import { headRow, tableClass, tableWrap, td, th } from '../sections';
import { DropConfirm, EmptyView, Field, ListLoading, LoadFailed, ViewHead, dangerLink, linkButton } from './MoreParts';
import { MongoSecret } from './MongoSecret';
import { RoleGate } from '../../../shared/RoleGate';

const NAME_RULE = 'Use 3-63 lowercase letters, digits or underscores, starting with a letter.';
type Ask = { readonly kind: 'rotate' | 'delete'; readonly name: string } | null;

export function MongoUsersView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const isDocumentDb = project.documentDb === true;
  const users = useMongoUsers(projectId, isDocumentDb);
  const endpoint = useProjectEndpoint(isDocumentDb ? projectId : undefined);
  const hostsApps = useHostsApps(projectId);
  const create = useCreateMongoUser(projectId);
  const rotate = useRotateMongoUser(projectId);
  const remove = useDeleteMongoUser(projectId);
  const [username, setUsername] = useState('');
  const [role, setRole] = useState<MongoUserRole>('read');
  const [shown, setShown] = useState<MongoUserCredential | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [ask, setAsk] = useState<Ask>(null);
  const [actionError, setActionError] = useState<unknown>(null);
  // Held from the click until it is saved: while a request that returns a password is out and while it is on screen.
  useHoldSecret('mongo-user-secret', shown !== null || create.isPending || rotate.isPending);

  if (!isDocumentDb) return <EmptyView title="Mongo users are available for projects created with DocumentDB." />;

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    const name = username.trim();
    setError(null);
    if (!MONGO_USERNAME_PATTERN.test(name)) { setError(NAME_RULE); return; }
    try {
      setShown(await create.mutateAsync({ username: name, role }));
      create.reset();
      setUsername('');
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not create the user'));
    }
  };

  const confirm = async () => {
    if (!ask) return;
    setActionError(null);
    try {
      if (ask.kind === 'rotate') setShown(await rotate.mutateAsync(ask.name));
      else {
        await remove.mutateAsync(ask.name);
        if (shown?.username === ask.name) setShown(null);
      }
      setAsk(null);
    } catch (err) {
      setActionError(err);
    }
  };

  const list = users.data?.users ?? [];
  const asking = ask?.kind === 'rotate' ? { title: 'Rotate password', label: 'Rotate password', text: `Give "${ask.name}" a new password? New logins with the old one stop working.` }
    : { title: 'Delete user', label: 'Delete user', text: `Delete "${ask?.name}"? Its connections are closed and it can no longer log in.` };
  return (
    <div data-testid="mongo-users-page">
      <ViewHead title="Mongo users" description="Extra logins for Mongo drivers and tools, one per application or service. They connect over the MongoDB protocol only and cannot log in with psql or any SQL client. A restored project starts with none of the source project's users: create them again." />
      {error && <p role="alert" className="mb-3 rounded-lg border border-bad-border bg-bad-surface px-3 py-2 text-sm text-bad-text">{error}</p>}
      {shown && <MongoSecret cred={shown} endpoint={endpoint.data} hostsApps={hostsApps} onDone={() => setShown(null)} />}
      <RoleGate projectId={project.projectId} need="admin" what="managing Mongo users" className="block">
        <form onSubmit={(e) => { void submit(e); }} className="mb-1 flex flex-wrap items-end gap-3" aria-label="New Mongo user">
          <Field id="mongo-user-name" label="User name"><input id="mongo-user-name" className={INPUT_CLASS} value={username} maxLength={63} placeholder="reporting" onChange={(e) => setUsername(e.target.value)} /></Field>
          <Field id="mongo-user-role" label="Role"><select id="mongo-user-role" className={INPUT_CLASS} value={role} onChange={(e) => setRole(e.target.value as MongoUserRole)}><option value="read">{ROLE_LABELS.read}</option><option value="readWrite">{ROLE_LABELS.readWrite}</option></select></Field>
          <button type="submit" className="pri" disabled={create.isPending || shown !== null}>{create.isPending ? 'Creating…' : 'Create user'}</button>
        </form>
      </RoleGate>
      <p className="mb-3 text-xs text-text-tertiary">3–63 lowercase letters, digits and underscores, starting with a letter.</p>
      {users.isPending && <ListLoading />}
      {users.isError && <LoadFailed what="users" error={users.error} onRetry={() => { void users.refetch(); }} />}
      {users.data && <p className="mb-2 text-xs text-text-tertiary">{list.length} of {users.data.limit} users</p>}
      {users.data && list.length === 0 && <EmptyView title="No Mongo users yet">Create one above; its password is shown once.</EmptyView>}
      {list.length > 0 && (
        <div className={tableWrap}>
          <table className={tableClass}>
            <thead><tr className={headRow}><th className={th}>User</th><th className={th}>Role</th><th className={th}>Created</th><th className={th}><span className="sr-only">Actions</span></th></tr></thead>
            <tbody>
              {list.map((u) => (
                <tr key={u.username} data-testid={`mongo-user-${u.username}`}>
                  <td className={td}><code className="text-xs">{u.username}</code></td>
                  <td className={td}>{ROLE_LABELS[u.role] ?? u.role}</td>
                  <td className={`${td} text-text-secondary`}>{u.createdAt ? formatInstant(u.createdAt) : '—'}</td>
                  <td className={`${td} space-x-3 text-right`}>
                    <RoleGate projectId={project.projectId} need="admin" what="managing Mongo users" quiet>
                      <button type="button" className={linkButton} aria-label={`Rotate password for ${u.username}`} disabled={shown !== null} onClick={() => { setActionError(null); setAsk({ kind: 'rotate', name: u.username }); }}>Rotate password</button>
                      <button type="button" className={dangerLink} aria-label={`Delete ${u.username}`} disabled={shown !== null} onClick={() => { setActionError(null); setAsk({ kind: 'delete', name: u.username }); }}>Delete</button>
                    </RoleGate>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <DropConfirm open={ask !== null} title={asking.title} confirmLabel={asking.label} message={asking.text} pending={rotate.isPending || remove.isPending} error={actionError} reset={() => setActionError(null)} onConfirm={() => { void confirm(); }} onClose={() => setAsk(null)} />
    </div>
  );
}
