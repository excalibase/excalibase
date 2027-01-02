import { useRef, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { toast } from 'sonner';
import { OPERATIONS, apiErrorMessage, type Operation } from '../../../../api/permissions';
import { useDeleteTablePermission, usePermissionDocument, useSaveTablePermission } from '../../../../hooks/usePermissions';
import { useColumns } from '../../../../hooks/useSchema';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { DEFAULT_ROLES, fullAccess, permissionFor, tableKey } from '../../../../utils/permissionModel';
import { USER_ID_VARIABLE, validatePermissionRole } from '../../../../utils/permissionRules';
import { PermissionEditor } from '../../../permissions/PermissionEditor';
import { SidePanel } from '../../../ui/SidePanel';
import { Skeleton } from '../../../ui/Skeleton';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { AllRowsQuestion } from './AllRowsQuestion';
import { ALL_ROWS, LABEL, cellOn, filterSummary, openAnyway, operationWord, pendingChanges, ruleKey, type AccessTable, type Draft, type RuleChange } from './apiAccessModel';
import { dataSearch } from './dataModel';

interface Editing {
  readonly table: AccessTable;
  readonly role: string;
  readonly operation: Operation;
}

function RuleEditor({ projectId, editing, onClose }: { readonly projectId: string; readonly editing: Editing; readonly onClose: () => void }) {
  const doc = usePermissionDocument(projectId, true);
  const columns = useColumns(projectId, editing.table.name);
  // Once open it stays open: a later reread does not take away what is being typed.
  const [ready, setReady] = useState(false);
  if (!ready && columns.data && !doc.isFetching) setReady(true);
  const { name } = editing.table;
  const notice = columns.isError && !columns.data
    ? (
      <ErrorState title={apiErrorMessage(columns.error, `The columns of ${name} could not be read`)} onRetry={() => void columns.refetch()}>
        No rule was changed. A rule can be edited here once the columns of {name} can be read.
      </ErrorState>
    )
    : <p className="text-sm text-text-tertiary">Reading the rule and the columns of {name}…</p>;
  const key = tableKey(editing.table.schema, editing.table.name);
  return (
    <PermissionEditor projectId={projectId} table={key} role={editing.role} operation={editing.operation} existing={permissionFor(doc.data, key, editing.role, editing.operation)}
      columns={(columns.data ?? []).map((c) => c.name)} onClose={onClose} notice={ready ? undefined : notice} />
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
  const [asked, setAsked] = useState<readonly RuleChange[] | null>(null);
  // Counts the closed questions, so a read that ends after Cancel sends nothing.
  const question = useRef(0);
  const [failure, setFailure] = useState<string | null>(null);

  if (roleLoading || (canDevelop && doc.isPending)) return <div className="space-y-2 p-4"><Skeleton className="h-6 w-1/3" /><Skeleton className="h-4 w-full" /></div>;
  if (!canDevelop) return <p className="p-5 text-sm text-text-secondary">API access can be viewed and changed by project developers and above.</p>;
  if (doc.isError) return <div className="p-5"><ErrorState title={apiErrorMessage(doc.error, 'The access rules could not be read')} onRetry={() => void doc.refetch()}>Nothing was changed.</ErrorState></div>;

  const fromDoc = doc.data?.tables.map((entry) => entry.role) ?? [];
  const roles = [...new Set([...DEFAULT_ROLES, ...fromDoc, ...added])];
  const shown = only ? tables.filter((t) => t.name === only) : tables;
  const changes = pendingChanges(doc.data, draft);

  // What is still to change by the rules as they are now: a rule another person saved meanwhile is not written over.
  // Null when they cannot be read.
  const readAgain = async () => {
    setSaving(true);
    const fresh = await doc.refetch();
    setSaving(false);
    return fresh.isError ? null : pendingChanges(fresh.data, draft);
  };
  const closeQuestion = () => {
    question.current += 1;
    setAsked(null);
  };
  const saveRules = async () => {
    const now = await readAgain();
    if (now?.some((change) => change.action === 'put')) setAsked(now);
    else if (now) await write(now);
  };
  const allowAllRows = async () => {
    const mine = question.current;
    const named = new Set(asked?.map((change) => ruleKey(change.table, change.role, change.operation)));
    const now = await readAgain();
    if (mine !== question.current) return;
    if (now?.some((change) => change.action === 'put' && !named.has(ruleKey(change.table, change.role, change.operation)))) {
      setAsked(now);
      return;
    }
    closeQuestion();
    if (now) await write(now);
  };

  const write = async (due: readonly RuleChange[]) => {
    if (due.length === 0) {
      setDraft({});
      toast.info('Nothing was saved: somebody else changed these rules in the meantime. The table shows them as they are now.');
      return;
    }
    setSaving(true);
    setFailure(null);
    try {
      for (const change of due) {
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
                const reads = filterSummary(doc.data, key, role);
                return (
                  <tr key={`${key}|${role}`} className="border-t border-border-primary">
                    <td className="px-3 py-[9px]">{t.name}</td>
                    <td className="px-3 py-[9px]"><span className="rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary">{role}</span></td>
                    {OPERATIONS.map((operation) => (
                      <td key={operation} className="px-3 py-[9px]">
                        <input type="checkbox" aria-label={`${t.name} ${role} ${operationWord(operation)}`} checked={cellOn(doc.data, draft, key, role, operation)}
                          onChange={(event) => setDraft((current) => ({ ...current, [ruleKey(key, role, operation)]: event.target.checked }))} />
                      </td>
                    ))}
                    <td className="px-3 py-[9px]">
                      <code className={reads === ALL_ROWS ? 'text-warn-text' : ''}>{reads}</code>
                      {openAnyway(doc.data, key, role) && <p className="text-xs text-warn-text">But anyone can read all rows without signing in (anon).</p>}
                      <span className="mt-1 flex flex-wrap gap-1">
                        {existing.map((operation) => (
                          <button key={operation} type="button" className="rounded border border-border-secondary px-1.5 py-0.5 text-xs text-purple-400 hover:bg-surface-hover" aria-label={`Edit ${operationWord(operation)} rule of ${role} on ${t.name}`}
                            onClick={() => setEditing({ table: t, role, operation })}>{LABEL[operation]}</button>
                        ))}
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
        <span><b className="text-text-primary">anon</b> = anyone: a request with no sign-in, with or without a key. <b className="text-text-primary">user</b> = signed-in end users of your app; <code>{USER_ID_VARIABLE}</code> is their id.</span>
        <span>A role&apos;s rules that exist are listed in the last column: pick Read, Insert, Update or Delete there to edit its row filter, columns or check. View as file shows every rule, read-only. Changes apply on save, no restart.</span>
      </div>
      <AllRowsQuestion asked={asked} tables={tables} onClose={closeQuestion} onConfirm={allowAllRows}
        onLimit={(table, role, operation) => { closeQuestion(); setEditing({ table, role, operation }); }} />
      {editing && <RuleEditor key={`${editing.table.schema}.${editing.table.name}|${editing.role}|${editing.operation}`} projectId={projectId} editing={editing} onClose={() => setEditing(null)} />}
      <SidePanel open={file} onClose={() => setFile(false)} title="Access rules" width="w-[32rem]">
        <pre className="overflow-auto whitespace-pre-wrap break-words rounded-lg border border-border-primary bg-bg-primary p-3 font-mono text-xs" data-testid="rules-file">{JSON.stringify(doc.data, null, 2)}</pre>
      </SidePanel>
    </div>
  );
}
