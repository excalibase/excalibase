import { useState } from 'react';
import { useColumns, useCreatePolicy, useDropPolicy, usePolicies, useTables, useUpdateTable } from '../../../../hooks/useSchema';
import { VisualJsonEditor } from '../../../policyEditor/VisualJsonEditor';
import { ConditionBuilder } from './rls/ConditionBuilder';
import { BLANK_POLICY, COMMANDS, parsePolicy, type PolicyFields } from './rls/rlsPolicy';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import type { DatabaseInstance } from '../../../../types';
import { headRow, tableClass, tableWrap, td, th } from '../sections';
import { ActionError, DropConfirm, EmptyView, Field, ListLoading, LoadFailed, ViewHead, dangerLink, formCard, mono, useSingleFlight } from './MoreParts';
import { groupBy } from './moreModel';
import { RoleGate, RoleReason } from '../../../shared/RoleGate';


function ExpressionField({ id, label, value, columns, onChange }: {
  readonly id: string; readonly label: string; readonly value: string; readonly columns: readonly string[]; readonly onChange: (sql: string) => void;
}) {
  return (
    <div className="space-y-2 border-t border-border-primary pt-3">
      <h5 className="text-xs font-semibold text-text-primary">{label === 'USING' ? 'Rows the policy covers (USING)' : 'Rows that may be written (WITH CHECK)'}</h5>
      <ConditionBuilder label={label} sql={value} columns={columns} onChange={onChange} />
      <Field id={id} label={`${label} expression`}><textarea id={id} rows={3} className={`${INPUT_CLASS} font-mono`} value={value} placeholder="owner_id = 42" onChange={(e) => onChange(e.target.value)} /></Field>
    </div>
  );
}

function PolicyVisual({ projectId, tableNames, policy: f, onChange }: {
  readonly projectId: string; readonly tableNames: readonly string[]; readonly policy: PolicyFields; readonly onChange: (next: PolicyFields) => void;
}) {
  const columns = (useColumns(projectId, f.table).data ?? []).map((column) => column.name);
  return (
    <div className="space-y-3">
      <Field id="policy-name" label="Policy name"><input id="policy-name" className={INPUT_CLASS} value={f.name} placeholder="owners_read_own_rows" onChange={(e) => onChange({ ...f, name: e.target.value })} /></Field>
      <Field id="policy-table" label="Table"><select id="policy-table" className={INPUT_CLASS} value={f.table} onChange={(e) => onChange({ ...f, table: e.target.value })}><option value="">Select table…</option>{tableNames.map((t) => <option key={t}>{t}</option>)}</select></Field>
      <Field id="policy-command" label="Command"><select id="policy-command" className={INPUT_CLASS} value={f.command} onChange={(e) => onChange({ ...f, command: e.target.value })}>{COMMANDS.map((c) => <option key={c}>{c}</option>)}</select></Field>
      <Field id="policy-roles" label="Roles" hint="Comma-separated role names; public means every role."><input id="policy-roles" className={INPUT_CLASS} value={f.roles} onChange={(e) => onChange({ ...f, roles: e.target.value })} /></Field>
      <ExpressionField id="policy-using" label="USING" value={f.using} columns={columns} onChange={(using) => onChange({ ...f, using })} />
      <ExpressionField id="policy-check" label="WITH CHECK" value={f.withCheck} columns={columns} onChange={(withCheck) => onChange({ ...f, withCheck })} />
    </div>
  );
}

function NewPolicyForm({ projectId, tableNames, onDone }: { readonly projectId: string; readonly tableNames: readonly string[]; readonly onDone: () => void }) {
  const create = useCreatePolicy(projectId);
  const [text, setText] = useState(() => JSON.stringify(BLANK_POLICY, null, 2));
  const once = useSingleFlight();
  const [pending, setPending] = useState(false);
  const parsed = parsePolicy(text);
  const ready = !pending && parsed.ok && parsed.value.name.trim() !== '' && parsed.value.table !== '';
  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (!ready) return;
    const f = parsed.value;
    once((done) => create.mutate({ name: f.name.trim(), table: f.table, command: f.command, roles: f.roles, using: f.using || undefined, withCheck: f.withCheck || undefined }, { onSuccess: onDone, onSettled: done }));
  };
  return (
    <form onSubmit={submit} className={`${formCard} mb-3`} aria-label="New policy">
      <VisualJsonEditor label="Policy" text={text} onTextChange={setText} parse={parsePolicy} onPendingChange={setPending}
        renderVisual={(policy, onChange) => <PolicyVisual projectId={projectId} tableNames={tableNames} policy={policy} onChange={onChange} />} />
      {!parsed.ok && <p className="mt-2 text-xs text-bad-text">{parsed.error}</p>}
      <ActionError error={create.error} fallback="The policy was not created" />
      <div className="mt-3 flex gap-2">
        <button type="submit" className="pri" disabled={!ready || create.isPending}>{create.isPending ? 'Creating…' : 'Create policy'}</button>
        <button type="button" className="btn" onClick={onDone}>Cancel</button>
      </div>
    </form>
  );
}

export function PoliciesView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const policies = usePolicies(projectId);
  const tables = useTables(projectId);
  const drop = useDropPolicy(projectId);
  const enable = useUpdateTable(projectId);
  const [creating, setCreating] = useState(false);
  const [dropping, setDropping] = useState<{ table: string; name: string } | null>(null);
  const [enabling, setEnabling] = useState<string | null>(null);
  const [asking, setAsking] = useState<string | null>(null);
  const once = useSingleFlight();
  const baseTables = (tables.data ?? []).filter((t) => t.type === 'BASE TABLE').map((t) => t.name);
  const confirmDrop = () => dropping && once((done) => drop.mutate(dropping, { onSuccess: () => setDropping(null), onSettled: done }));
  const turnOn = () => asking && once((done) => { setEnabling(asking); enable.mutate({ tableName: asking, rlsEnabled: true }, { onSuccess: () => setAsking(null), onSettled: () => { setEnabling(null); done(); } }); });

  if (policies.isPending) return <ListLoading />;
  if (policies.isError) return <LoadFailed what="policies" error={policies.error} onRetry={() => { void policies.refetch(); }} />;
  return (
    <div data-testid="rls-page">
      <ViewHead title="Row-level security" description="Policies decide which rows a role may read or change." action={<RoleGate projectId={projectId} need="developer" what="changing row-level security" quiet><button type="button" className="pri" disabled={creating} onClick={() => setCreating(true)}>New policy</button></RoleGate>} />
      {creating && <NewPolicyForm projectId={projectId} tableNames={baseTables} onDone={() => setCreating(false)} />}
      <RoleReason projectId={projectId} need="developer" what="changing row-level security" />
      <section aria-label="Enable RLS per table" className="mb-4">
        <h4 className="mb-2 text-xs font-semibold uppercase tracking-wide text-text-tertiary">Enable RLS per table</h4>
        <RoleGate projectId={projectId} need="developer" what="changing row-level security" quiet>
          <div className="flex flex-wrap gap-2">
            {baseTables.map((t) => <button key={t} type="button" className="btn" aria-label={`Enable RLS on ${t}`} disabled={enabling !== null} onClick={() => { enable.reset(); setAsking(t); }}>{t}</button>)}
          </div>
        </RoleGate>
        {tables.isError && <ActionError error={tables.error} fallback="The tables could not be loaded" />}
      </section>
      <ConfirmModal open={asking !== null} onClose={() => setAsking(null)} onConfirm={() => { turnOn(); }} title="Enable row-level security" confirmLabel="Enable RLS" loading={enable.isPending}
        message={`Turn on row-level security for "${asking}"? A table with RLS on and no policy returns no rows to non-owner roles, so add a policy first or right after.`}>
        <ActionError error={enable.error} fallback="Row-level security was not enabled" />
      </ConfirmModal>
      {policies.data.length === 0 && <EmptyView title="No policies yet">Without a policy, a table with RLS on hides every row from non-owner roles.</EmptyView>}
      <div className="space-y-3">
        {groupBy(policies.data, (p) => p.table).map(([table, list]) => (
          <section key={table} aria-label={`Policies on ${table}`} className={tableWrap}>
            <h4 className="border-b border-border-primary bg-surface-card px-3 py-2 text-xs font-semibold text-text-primary">{table}</h4>
            <table className={tableClass}>
              <thead><tr className={headRow}>{['Policy', 'Command', 'Roles', 'USING', 'WITH CHECK'].map((h) => <th key={h} className={th}>{h}</th>)}<th className={th}><span className="sr-only">Actions</span></th></tr></thead>
              <tbody>
                {list.map((p) => (
                  <tr key={p.name} data-testid={`policy-row-${p.name}`}>
                    <td className={`${td} font-medium text-text-primary`}>{p.name}</td>
                    <td className={td}>{p.command}</td>
                    <td className={td}>{p.roles}</td>
                    <td className={`${td} ${mono}`}>{p.using || '-'}</td>
                    <td className={`${td} ${mono}`}>{p.withCheck || '-'}</td>
                    <td className={`${td} text-right`}><RoleGate projectId={projectId} need="developer" what="changing row-level security" quiet><button type="button" className={dangerLink} aria-label={`Drop policy ${p.name}`} onClick={() => setDropping({ table, name: p.name })}>Drop</button></RoleGate></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
        ))}
      </div>
      <DropConfirm open={dropping !== null} title="Drop policy" confirmLabel="Drop policy" message={`Drop the policy "${dropping?.name}" from "${dropping?.table}"? The rows it allowed may become hidden or exposed. This cannot be undone.`}
        pending={drop.isPending} error={drop.error} reset={drop.reset} onConfirm={confirmDrop} onClose={() => setDropping(null)} />
    </div>
  );
}
