import { useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { toast } from 'sonner';
import { OPERATIONS, apiErrorMessage, type Operation } from '../../../../api/permissions';
import { useDeleteTablePermission, usePermissionDocument, useSaveTablePermission } from '../../../../hooks/usePermissions';
import { useColumns } from '../../../../hooks/useSchema';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { DEFAULT_ROLES, fullAccess, permissionFor, tableKey } from '../../../../utils/permissionModel';
import { validatePermissionRole } from '../../../../utils/permissionRules';
import { PermissionEditor } from '../../../permissions/PermissionEditor';
import { SidePanel } from '../../../ui/SidePanel';
import { Skeleton } from '../../../ui/Skeleton';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { cellOn, filterSummary, pendingChanges, ruleKey, type Draft } from './apiAccessModel';
import { dataSearch } from './dataModel';

const LABEL: Record<Operation, string> = { select: 'Read', insert: 'Insert', update: 'Update', delete: 'Delete' };

export interface AccessTable {
  readonly name: string;
  readonly schema: string;
}

interface Editing {
  readonly table: AccessTable;
  readonly role: string;
  readonly operation: Operation;
}

function RuleEditor({ projectId, editing, onClose }: { readonly projectId: string; readonly editing: Editing; readonly onClose: () => void }) {
  const doc = usePermissionDocument(projectId, true);
  const columns = useColumns(projectId, editing.table.name);
  if (!doc.data || !columns.data) return null;
  const key = tableKey(editing.table.schema, editing.table.name);
  return (
    <PermissionEditor projectId={projectId} table={key} role={editing.role} operation={editing.operation} existing={permissionFor(doc.data, key, editing.role, editing.operation)}
      columns={columns.data.map((c) => c.name)} onClose={onClose} />
  );
}

function AddRole({ roles, onAdd }: { readonly roles: readonly string[]; readonly onAdd: (role: string) => void }) {
  const [name, setName] = useState('');
  const [problem, setProblem] = useState<string | null>(null);
  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    const role = name.trim();
    const error = validatePermissionRole(role) ?? (roles.includes(role) ? `${role} is already in the grid` : null);
    setProblem(error);
    if (error) return;
    onAdd(role);
    setName('');
  };
  return (
    <form onSubmit={submit} className="flex flex-wrap items-center gap-2">
      <input className="inp w-full font-mono sm:w-56" aria-label="New role" value={name} onChange={(event) => setName(event.target.value)} placeholder="custom role, e.g. editor" />
      <button type="submit" className="btn">Add role</button>
      {problem && <span role="alert" className="text-xs text-bad-text" data-testid="add-role-error">{problem}</span>}
    </form>
  );
}

// The API access view (ApiAccess board): who can use each table through GraphQL and REST, saved in one step.
export function ApiAccessView({ projectId, tables, only = '' }: { readonly projectId: string; readonly tables: readonly AccessTable[]; readonly only?: string }) {
  const [params] = useSearchParams();
  const { canDevelop, isLoading: roleLoading } = useProjectRole(projectId);
  const doc = usePermissionDocument(projectId, canDevelop);
  const save = useSaveTablePermission(projectId);
  const remove = useDeleteTablePermission(projectId);
  const [draft, setDraft] = useState<Draft>({});
  const [added, setAdded] = useState<string[]>([]);
  const [editing, setEditing] = useState<Editing | null>(null);
  const [file, setFile] = useState(false);
  const [saving, setSaving] = useState(false);
  const [failure, setFailure] = useState<string | null>(null);

  if (roleLoading || (canDevelop && doc.isPending)) return <div className="space-y-2 p-4"><Skeleton className="h-6 w-1/3" /><Skeleton className="h-4 w-full" /></div>;
  if (!canDevelop) return <p className="p-5 text-sm text-text-secondary">API access can be viewed and changed by project developers and above.</p>;
  if (doc.isError) return <div className="p-5"><ErrorState title={apiErrorMessage(doc.error, 'The access rules could not be read')} onRetry={() => void doc.refetch()}>Nothing was changed.</ErrorState></div>;

  const fromDoc = doc.data?.tables.map((entry) => entry.role) ?? [];
  const roles = [...new Set([...DEFAULT_ROLES, ...fromDoc, ...added])];
  const shown = only ? tables.filter((t) => t.name === only) : tables;
  const changes = pendingChanges(doc.data, draft);

  const saveRules = async () => {
    setSaving(true);
    setFailure(null);
    try {
      for (const change of changes) {
        if (change.action === 'put') await save.mutateAsync({ table: change.table, role: change.role, operation: change.operation, permission: fullAccess(change.operation) });
        else await remove.mutateAsync({ table: change.table, role: change.role, operation: change.operation });
      }
      setDraft({});
      toast.success('Access rules saved');
    } catch (error) {
      setFailure(apiErrorMessage(error, 'The rules could not be saved'));
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="flex min-w-0 flex-1 flex-col" data-testid="api-access">
      <div className="flex flex-wrap items-center gap-2 border-b border-border-primary px-3.5 py-2.5">
        <span className="font-semibold">API access</span>
        {only && <span className="text-text-secondary">{only} only. <Link to={{ search: dataSearch(params, { view: 'api', table: '' }).toString() }} className="text-purple-400 hover:underline">Show every table</Link></span>}
        <span className="text-text-tertiary">Who can use each table through GraphQL and REST. Nothing is allowed until you tick it.</span>
        <span className="ml-auto flex gap-2">
          <button type="button" className="btn" onClick={() => setFile(true)}>View as file</button>
          <button type="button" className="pri" onClick={() => void saveRules()} disabled={changes.length === 0 || saving}>{saving ? 'Saving…' : 'Save rules'}</button>
        </span>
      </div>
      {failure && <p role="alert" className="px-3.5 pt-2 text-xs text-bad-text" data-testid="api-access-error">{failure} Rules that were already saved stay saved.</p>}
      <div className="flex-1 overflow-auto">
        {shown.length === 0 ? <p className="p-6 text-center text-text-tertiary">No tables yet, so there is nothing to open up.</p> : (
          <table className="w-full border-collapse text-[13px]">
            <thead><tr className="bg-surface-card text-left text-text-tertiary">
              <th className="px-3 py-[9px] font-medium">Table</th><th className="px-3 py-[9px] font-medium">Role</th>
              {OPERATIONS.map((operation) => <th key={operation} className="px-3 py-[9px] font-medium">{LABEL[operation]}</th>)}
              <th className="px-3 py-[9px] font-medium">Only rows where</th>
            </tr></thead>
            <tbody>
              {shown.flatMap((t) => roles.map((role) => {
                const key = tableKey(t.schema, t.name);
                const existing = OPERATIONS.filter((operation) => permissionFor(doc.data, key, role, operation) !== undefined);
                return (
                  <tr key={`${key}|${role}`} className="border-t border-border-primary">
                    <td className="px-3 py-[9px]">{t.name}</td>
                    <td className="px-3 py-[9px]"><span className="rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary">{role}</span></td>
                    {OPERATIONS.map((operation) => (
                      <td key={operation} className="px-3 py-[9px]">
                        <input type="checkbox" aria-label={`${t.name} ${role} ${operation === 'select' ? 'read' : operation}`} checked={cellOn(doc.data, draft, key, role, operation)}
                          onChange={(event) => setDraft((current) => ({ ...current, [ruleKey(key, role, operation)]: event.target.checked }))} />
                      </td>
                    ))}
                    <td className="px-3 py-[9px]">
                      <code className={filterSummary(doc.data, key, role) === 'all rows' ? 'text-text-tertiary' : ''}>{filterSummary(doc.data, key, role)}</code>
                      <span className="mt-1 flex flex-wrap gap-1">
                        {existing.map((operation) => {
                          const word = operation === 'select' ? 'read' : operation;
                          return (
                            <button key={operation} type="button" className="rounded border border-border-secondary px-1.5 py-0.5 text-xs text-purple-400 hover:bg-surface-hover" aria-label={`Edit ${word} rule of ${role} on ${t.name}`}
                              onClick={() => setEditing({ table: t, role, operation })}>{LABEL[operation]}</button>
                          );
                        })}
                      </span>
                    </td>
                  </tr>
                );
              }))}
            </tbody>
          </table>
        )}
      </div>
      <div className="flex flex-col gap-2 border-t border-border-primary px-3.5 py-3 text-xs text-text-tertiary">
        <AddRole roles={roles} onAdd={(role) => setAdded((current) => [...current, role])} />
        <span><b className="text-text-primary">anon</b> = anyone: a request with no sign-in, with or without a key. <b className="text-text-primary">user</b> = signed-in end users of your app; <code>jwt.sub</code> is their id.</span>
        <span>A role&apos;s rules that exist are listed in the last column: pick Read, Insert, Update or Delete there to edit its row filter, columns or check. View as file shows every rule, read-only. Changes apply on save, no restart.</span>
      </div>
      {editing && <RuleEditor key={`${editing.table.schema}.${editing.table.name}|${editing.role}|${editing.operation}`} projectId={projectId} editing={editing} onClose={() => setEditing(null)} />}
      <SidePanel open={file} onClose={() => setFile(false)} title="Access rules" width="w-[32rem]">
        <pre className="overflow-auto whitespace-pre-wrap break-words rounded-lg border border-border-primary bg-bg-primary p-3 font-mono text-xs" data-testid="rules-file">{JSON.stringify(doc.data, null, 2)}</pre>
      </SidePanel>
    </div>
  );
}
