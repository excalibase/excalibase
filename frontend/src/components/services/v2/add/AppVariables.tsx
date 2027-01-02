import { useState } from 'react';
import { DATABASE_VARIABLES, MYSQL_DATABASE_VARIABLES } from '../../../../api/apps';
import type { DatabaseOption } from '../../../../api/projectDatabases';
import { emptyEnvRow, looksSecret, type EnvRow } from '../../../containers/appFormModel';
import { HINT, FIELD_ERROR } from './fieldStyles';

interface Props {
  readonly rows: readonly EnvRow[];
  readonly errors?: Record<number, string>;
  // The databases the app can read, its own first.
  readonly databases?: readonly DatabaseOption[];
  readonly onRows: (rows: EnvRow[]) => void;
  // The row being typed, so a deploy does not lose it.
  readonly onDraft: (draft: EnvRow | null) => void;
}

const BADGE = 'whitespace-nowrap rounded-full border border-border-secondary px-2 py-0.5 text-xs text-text-secondary';

function badge(row: EnvRow, databases: readonly DatabaseOption[]): string {
  if (row.kind === 'reference') {
    const database = row.source ? databases.find(({ ref }) => ref === row.source)?.label ?? row.source : databases[0]?.label;
    return ['Reference · Database', database, '› ' + row.variable].filter(Boolean).join(' ');
  }
  if (row.kind === 'secret') return 'Secret · stored encrypted';
  return `Plain value · ${row.value || 'empty'}`;
}

function draftRow(name: string, value: string, secret: boolean): EnvRow {
  const kind = secret || looksSecret(name) ? 'secret' : 'literal';
  return { ...emptyEnvRow(), name, kind, value: kind === 'literal' ? value : '', secretValue: kind === 'secret' ? value : '' };
}

// Variables an app starts with: plain values, secrets and references that follow the database.
export function AppVariables({ rows, errors, databases = [], onRows, onDraft }: Props) {
  const [name, setName] = useState('');
  const [value, setValue] = useState('');
  const [secret, setSecret] = useState(false);
  // A reference picked before its name is typed waits here.
  const [held, setHeld] = useState('');
  const [unnamed, setUnnamed] = useState(false);
  // The app's own database is its variable alone, as before; another is stored by the name it is referred to by.
  const several = databases.length > 1;
  const references = databases.flatMap(({ ref, label, mysql }, at) => (mysql ? MYSQL_DATABASE_VARIABLES : DATABASE_VARIABLES).map((variable) => ({
    key: at > 0 ? `${ref} ${variable}` : variable, text: `${several ? label : 'Database'} › ${variable}`, variable, source: at > 0 ? ref : undefined,
  })));
  const referenceRow = (n: string, key: string): EnvRow => {
    const found = references.find((reference) => reference.key === key);
    return { ...emptyEnvRow(), name: n, kind: 'reference', variable: found?.variable ?? '', source: found?.source };
  };

  const rowOf = (n: string, v: string, s: boolean, ref: string): EnvRow => (ref ? referenceRow(n, ref) : draftRow(n, v, s));
  const edit = (next: { name?: string; value?: string; secret?: boolean; held?: string }) => {
    const n = next.name ?? name;
    const v = next.value ?? value;
    const s = next.secret ?? secret;
    const ref = next.held ?? held;
    setName(n);
    setValue(v);
    setSecret(s);
    setHeld(ref);
    setUnnamed(false);
    onDraft(n === '' && v === '' && ref === '' ? null : rowOf(n, v, s, ref));
  };
  const clear = () => {
    setName('');
    setValue('');
    setSecret(false);
    setHeld('');
    setUnnamed(false);
    onDraft(null);
  };
  const add = () => {
    if (name === '') {
      setUnnamed(value !== '' || held !== '');
      return;
    }
    onRows([...rows, rowOf(name, value, secret, held)]);
    clear();
  };
  const reference = (variable: string) => {
    if (name === '' || variable === '') {
      edit({ held: variable, value: '' });
      return;
    }
    onRows([...rows, referenceRow(name, variable)]);
    clear();
  };

  const draftError = errors?.[rows.length] ?? (unnamed ? 'Give the variable a name.' : undefined);

  return (
    <fieldset className="flex flex-col gap-2 rounded-lg border border-border-primary p-3">
      <legend className="px-1 text-[13px] font-semibold">Variables</legend>
      {rows.map((row, index) => (
        <div key={row.id} className="flex flex-wrap items-center gap-2">
          <code className="text-[13px]">{row.name}</code>
          <span className={BADGE}>{badge(row, databases)}</span>
          <button type="button" className="ghost ml-auto" aria-label={`Remove ${row.name}`} onClick={() => onRows(rows.filter((_, i) => i !== index))}>✕</button>
          {errors?.[index] && <span className={`${FIELD_ERROR} basis-full`}>{errors[index]}</span>}
        </div>
      ))}
      <div className="flex flex-wrap items-center gap-2">
        <input className="inp w-44 font-mono" aria-label="New variable name" placeholder="NAME" value={name} onChange={(event) => edit({ name: event.target.value })} />
        <input className="inp min-w-[10rem] flex-1" aria-label="New variable value" type={secret || looksSecret(name) ? 'password' : 'text'} autoComplete="off" placeholder="value, or pick a reference" value={value} disabled={held !== ''} onChange={(event) => edit({ value: event.target.value })} />
        <label className="flex items-center gap-1.5 text-xs text-text-secondary">
          <input type="checkbox" aria-label="New variable is a secret" checked={secret || looksSecret(name)} disabled={looksSecret(name)} onChange={(event) => edit({ secret: event.target.checked })} /> Secret
        </label>
        <select className="inp" aria-label="Reference" value={held} disabled={references.length === 0} title={references.length > 0 ? undefined : 'No database is ready to reference yet'} onChange={(event) => reference(event.target.value)}>
          <option value="">Reference ▾</option>
          {references.map(({ key, text }) => <option key={key} value={key}>{text}</option>)}
        </select>
        <button type="button" className="btn" onClick={add}>Add variable</button>
      </div>
      {draftError && <span role="alert" className={FIELD_ERROR}>{draftError}</span>}
      <span className={HINT}>References follow the service: a password reset updates the app on its next deploy. Values are stored encrypted and never shown in logs.</span>
    </fieldset>
  );
}
