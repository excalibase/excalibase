import { useState } from 'react';
import { useColumns, useCreateIndex, useDropIndex, useIndexes, useTables } from '../../../../hooks/useSchema';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import { indexTypesFor } from '../../../../utils/engineSql';
import { isMySQLProject } from '../../../../utils/engine';
import type { DatabaseInstance } from '../../../../types';
import { headRow, tableClass, tableWrap, td, th } from '../sections';
import { ActionError, DropConfirm, EmptyView, Field, ListLoading, LoadFailed, ViewHead, dangerLink, formCard, mono, useSingleFlight } from './MoreParts';
import { RoleGate, RoleReason } from '../../../shared/RoleGate';

interface DropTarget { readonly name: string; readonly table: string; readonly schema: string | undefined }
interface Draft { name: string; columns: string[]; unique: boolean; type: string }
const BLANK: Draft = { name: '', columns: [], unique: false, type: 'btree' };

function NewIndexForm({ project, table, schema, onDone }: { readonly project: DatabaseInstance; readonly table: string; readonly schema: string | undefined; readonly onDone: () => void }) {
  const columns = useColumns(project.projectId, table, schema);
  const create = useCreateIndex(project.projectId);
  const [draft, setDraft] = useState<Draft>(BLANK);
  const once = useSingleFlight();
  const ready = draft.name.trim() !== '' && draft.columns.length > 0;
  const toggle = (name: string) => setDraft((d) => ({ ...d, columns: d.columns.includes(name) ? d.columns.filter((c) => c !== name) : [...d.columns, name] }));
  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (!ready) return;
    once((done) => create.mutate({ name: draft.name.trim(), table, schema, columns: draft.columns, unique: draft.unique, type: draft.type }, { onSuccess: onDone, onSettled: done }));
  };
  return (
    <form onSubmit={submit} className={`${formCard} mb-3`} aria-label="New index">
      <Field id="index-name" label="Index name"><input id="index-name" className={INPUT_CLASS} value={draft.name} placeholder="orders_customer_id_idx" onChange={(e) => setDraft({ ...draft, name: e.target.value })} /></Field>
      <fieldset className="space-y-1.5"><legend className="mb-1 text-xs text-text-secondary">Columns of {table}</legend>
        {columns.isError && <ActionError error={columns.error} fallback="The columns could not be loaded" />}
        {(columns.data ?? []).map((c) => (
          <label key={c.name} className="flex items-center gap-2 text-sm text-text-secondary">
            <input type="checkbox" checked={draft.columns.includes(c.name)} onChange={() => toggle(c.name)} />
            {c.name} <span className="text-xs text-text-tertiary">({c.dataType})</span>
          </label>
        ))}
      </fieldset>
      <label className="flex items-center gap-2 text-sm text-text-secondary"><input type="checkbox" checked={draft.unique} onChange={(e) => setDraft({ ...draft, unique: e.target.checked })} />Unique</label>
      <Field id="index-type" label="Type">
        <select id="index-type" className={INPUT_CLASS} value={draft.type} onChange={(e) => setDraft({ ...draft, type: e.target.value })}>
          {indexTypesFor(isMySQLProject(project)).map((t) => <option key={t} value={t}>{t}</option>)}
        </select>
      </Field>
      <ActionError error={create.error} fallback="The index was not created" />
      <div className="flex gap-2">
        <button type="submit" className="pri" disabled={!ready || create.isPending}>{create.isPending ? 'Creating…' : 'Create index'}</button>
        <button type="button" className="btn" onClick={onDone}>Cancel</button>
      </div>
    </form>
  );
}

// One option per table, its schema inside the value: two tables of one name in two schemas stay two choices.
const optionValue = (schema: string, name: string) => JSON.stringify([schema, name]);
function parseOption(value: string): { schema: string; name: string } | null {
  if (value === '') return null;
  const [schema, name] = JSON.parse(value) as [string, string];
  return { schema, name };
}

// What the server takes for a table that names no schema: a MySQL project's database (it refuses any other name),
// else nothing, so the server's own default (public) applies.
const defaultSchema = (project: DatabaseInstance) => (isMySQLProject(project) ? (project.databaseName || undefined) : 'public');

export function IndexesView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const tables = useTables(projectId);
  const [choice, setChoice] = useState('');
  const picked = parseOption(choice);
  const table = picked?.name ?? '';
  const schema = picked?.schema || defaultSchema(project);
  const indexes = useIndexes(projectId, table, schema);
  const drop = useDropIndex(projectId);
  const [creating, setCreating] = useState(false);
  const [dropping, setDropping] = useState<DropTarget | null>(null);
  const once = useSingleFlight();
  const confirmDrop = () => dropping && once((done) => drop.mutate(dropping, { onSuccess: () => setDropping(null), onSettled: done }));

  const labels = new Set((tables.data ?? []).filter((t, i, all) => all.some((o, j) => j !== i && o.name === t.name)).map((t) => t.name));

  if (tables.isPending) return <ListLoading />;
  if (tables.isError) return <LoadFailed what="tables" error={tables.error} onRetry={() => { void tables.refetch(); }} />;

  return (
    <div data-testid="indexes-page">
      <ViewHead title="Indexes" description="Indexes on the tables of this database."
        action={<RoleGate projectId={projectId} need="developer" what="changing indexes" quiet><button type="button" className="pri" disabled={!table || creating} onClick={() => setCreating(true)}>New index</button></RoleGate>} />
      <RoleReason projectId={projectId} need="developer" what="changing indexes" />
      <div className="mb-3 max-w-xs">
        <Field id="index-table" label="Table">
          <select id="index-table" className={INPUT_CLASS} value={choice} onChange={(e) => { setChoice(e.target.value); setCreating(false); }}>
            <option value="">Select a table…</option>
            {tables.data.map((t) => <option key={optionValue(t.schema, t.name)} value={optionValue(t.schema, t.name)}>{labels.has(t.name) ? `${t.schema}.${t.name}` : t.name}</option>)}
          </select>
        </Field>
      </div>
      {creating && table && <NewIndexForm key={table} project={project} table={table} schema={schema} onDone={() => setCreating(false)} />}
      {!table && <EmptyView title="Select a table to see its indexes" />}
      {table && indexes.isPending && <ListLoading />}
      {table && indexes.isError && <LoadFailed what="indexes" error={indexes.error} onRetry={() => { void indexes.refetch(); }} />}
      {table && indexes.data && (indexes.data.length === 0 ? <EmptyView title={`No indexes on ${table}`}>Queries that filter on a column can be faster with one.</EmptyView> : (
        <div className={tableWrap}>
          <table className={tableClass}>
            <thead><tr className={headRow}><th className={th}>Name</th><th className={th}>Columns</th><th className={th}>Unique</th><th className={th}>Type</th><th className={th}><span className="sr-only">Actions</span></th></tr></thead>
            <tbody>
              {indexes.data.map((i) => (
                <tr key={i.name}>
                  <td className={`${td} font-medium text-text-primary`}>{i.name}</td>
                  <td className={`${td} ${mono}`}>{i.columns.join(', ')}</td>
                  <td className={td}>{i.unique ? 'yes' : 'no'}</td>
                  <td className={`${td} text-text-secondary`}>{i.type}</td>
                  <td className={`${td} text-right`}><RoleGate projectId={projectId} need="developer" what="changing indexes" quiet><button type="button" className={dangerLink} aria-label={`Drop index ${i.name}`} onClick={() => setDropping({ name: i.name, table, schema })}>Drop</button></RoleGate></td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ))}
      <DropConfirm open={dropping !== null} title="Drop index" confirmLabel="Drop index" message={`Drop the index "${dropping?.name}" on "${dropping?.table}"? Queries that used it get slower. This cannot be undone.`}
        pending={drop.isPending} error={drop.error} reset={drop.reset} onConfirm={confirmDrop} onClose={() => setDropping(null)} />
    </div>
  );
}
