import { useState } from 'react';
import { useCreateTrigger, useDropTrigger, useFunctions, useTables, useTriggers } from '../../../../hooks/useSchema';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import type { DatabaseInstance } from '../../../../types';
import { groupBy } from './moreModel';
import { headRow, tableClass, tableWrap, td, th } from '../sections';
import { ActionError, DropConfirm, EmptyView, Field, ListLoading, LoadFailed, ViewHead, dangerLink, formCard, mono, useSingleFlight } from './MoreParts';
import { RoleGate, RoleReason } from '../../../shared/RoleGate';

const EVENTS = ['INSERT', 'UPDATE', 'DELETE', 'TRUNCATE'];
const TIMINGS = ['BEFORE', 'AFTER', 'INSTEAD OF'];
const BLANK = { name: '', table: '', event: 'INSERT', timing: 'BEFORE', function: '' };

function Select({ id, label, value, options, onChange, placeholder }: { readonly id: string; readonly label: string; readonly value: string; readonly options: readonly string[]; readonly onChange: (v: string) => void; readonly placeholder?: string }) {
  return (
    <Field id={id} label={label}>
      <select id={id} className={INPUT_CLASS} value={value} onChange={(e) => onChange(e.target.value)}>
        {placeholder && <option value="">{placeholder}</option>}
        {options.map((o) => <option key={o} value={o}>{o}</option>)}
      </select>
    </Field>
  );
}

function NewTriggerForm({ projectId, onDone }: { readonly projectId: string; readonly onDone: () => void }) {
  const tables = useTables(projectId);
  const functions = useFunctions(projectId);
  const create = useCreateTrigger(projectId);
  const [f, setF] = useState(BLANK);
  const once = useSingleFlight();
  const ready = f.name.trim() !== '' && f.table !== '' && f.function !== '';
  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (!ready) return;
    once((done) => create.mutate({ ...f, name: f.name.trim() }, { onSuccess: onDone, onSettled: done }));
  };
  return (
    <form onSubmit={submit} className={`${formCard} mb-3`} aria-label="New trigger">
      <Field id="trigger-name" label="Trigger name"><input id="trigger-name" className={INPUT_CLASS} value={f.name} placeholder="orders_set_updated_at" onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
      <Select id="trigger-table" label="Table" value={f.table} placeholder="Select table…" options={(tables.data ?? []).map((t) => t.name)} onChange={(table) => setF({ ...f, table })} />
      <Select id="trigger-event" label="Event" value={f.event} options={EVENTS} onChange={(event) => setF({ ...f, event })} />
      <Select id="trigger-timing" label="Timing" value={f.timing} options={TIMINGS} onChange={(timing) => setF({ ...f, timing })} />
      <Select id="trigger-function" label="Function" value={f.function} placeholder="Select function…" options={(functions.data ?? []).map((fn) => fn.name)} onChange={(fn) => setF({ ...f, function: fn })} />
      {(tables.isError || functions.isError) && <ActionError error={tables.error ?? functions.error} fallback="The tables or functions could not be loaded" />}
      <ActionError error={create.error} fallback="The trigger was not created" />
      <div className="flex gap-2">
        <button type="submit" className="pri" disabled={!ready || create.isPending}>{create.isPending ? 'Creating…' : 'Create trigger'}</button>
        <button type="button" className="btn" onClick={onDone}>Cancel</button>
      </div>
    </form>
  );
}

export function TriggersView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const list = useTriggers(projectId);
  const drop = useDropTrigger(projectId);
  const [creating, setCreating] = useState(false);
  const [dropping, setDropping] = useState<{ name: string; table: string } | null>(null);
  const once = useSingleFlight();
  const confirmDrop = () => dropping && once((done) => drop.mutate(dropping, { onSuccess: () => setDropping(null), onSettled: done }));

  if (list.isPending) return <ListLoading />;
  if (list.isError) return <LoadFailed what="triggers" error={list.error} onRetry={() => { void list.refetch(); }} />;
  const byTable = groupBy(list.data, (t) => t.table);
  return (
    <div data-testid="triggers-page">
      <ViewHead title="Triggers" description="Triggers defined on tables of this database." action={<RoleGate projectId={projectId} need="developer" what="changing triggers" quiet><button type="button" className="pri" disabled={creating} onClick={() => setCreating(true)}>New trigger</button></RoleGate>} />
      {creating && <NewTriggerForm projectId={projectId} onDone={() => setCreating(false)} />}
      <RoleReason projectId={projectId} need="developer" what="changing triggers" />
      {list.data.length === 0 && <EmptyView title="No triggers yet">A trigger runs a function when rows of a table change.</EmptyView>}
      <div className="space-y-3">
        {byTable.map(([table, triggers]) => (
          <section key={table} aria-label={`Triggers on ${table}`} className={tableWrap}>
            <h4 className="border-b border-border-primary bg-surface-card px-3 py-2 text-xs font-semibold text-text-primary">{table} <span className="font-normal text-text-tertiary">· {triggers.length} {triggers.length === 1 ? 'trigger' : 'triggers'}</span></h4>
            <table className={tableClass}>
              <thead><tr className={headRow}><th className={th}>Name</th><th className={th}>Event</th><th className={th}>Timing</th><th className={th}>Function</th><th className={th}>Enabled</th><th className={th}><span className="sr-only">Actions</span></th></tr></thead>
              <tbody>
                {triggers.map((t) => (
                  <tr key={t.name}>
                    <td className={`${td} font-medium text-text-primary`}>{t.name}</td>
                    <td className={td}>{t.event}</td>
                    <td className={td}>{t.timing}</td>
                    <td className={`${td} ${mono}`}>{t.function}</td>
                    <td className={`${td} ${t.enabled ? 'text-ok-text' : 'text-text-tertiary'}`}>{t.enabled ? 'enabled' : 'disabled'}</td>
                    <td className={`${td} text-right`}><RoleGate projectId={projectId} need="developer" what="changing triggers" quiet><button type="button" className={dangerLink} aria-label={`Drop trigger ${t.name}`} onClick={() => setDropping({ name: t.name, table: t.table })}>Drop</button></RoleGate></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
        ))}
      </div>
      <DropConfirm open={dropping !== null} title="Drop trigger" confirmLabel="Drop trigger" message={`Drop the trigger "${dropping?.name}" on "${dropping?.table}"? Its function stops running on that table. This cannot be undone.`}
        pending={drop.isPending} error={drop.error} reset={drop.reset} onConfirm={confirmDrop} onClose={() => setDropping(null)} />
    </div>
  );
}
