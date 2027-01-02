import { useState } from 'react';
import { DATABASE_VARIABLES, MYSQL_DATABASE_VARIABLES } from '../../../../api/apps';
import type { DatabaseOption } from '../../../../api/projectDatabases';
import { looksSecret } from '../../../containers/appFormModel';
import { PORT_VARIABLE_NOTE } from '../../../containers/pipelineCopy';
import type { VariableDraft } from './variableEdits';

interface Props {
  readonly editing?: string;
  readonly initial?: { readonly kind: 'Reference' | 'Secret' | 'Plain'; readonly value: string; readonly reference?: PickedReference };
  // The project's databases, this app's own first, so a variable can follow one of them.
  readonly databases?: readonly DatabaseOption[];
  // What was typed before this form was last left, and where each change of it is kept.
  readonly draft?: TypedVariable;
  readonly onDraft?: (typed: TypedVariable | undefined) => void;
  // What happened to the variable while its change was typed.
  readonly note?: string;
  readonly busy: boolean;
  readonly error?: string;
  readonly onSubmit: (draft: VariableDraft) => void;
  readonly onCancel?: () => void;
}

// A variable of a database; no source is the app's own.
export interface PickedReference {
  readonly source?: string;
  readonly variable: string;
}

export interface TypedVariable {
  readonly name: string;
  readonly value: string;
  readonly secret: boolean;
  readonly reference?: PickedReference;
}

const field = 'flex min-w-0 flex-1 flex-col gap-1 text-xs text-text-tertiary';

// One form for a new variable and for changing one. Secrets are typed, sent once and never filled back in.
export function VariableForm({ editing, initial, databases = [], draft, onDraft, note, busy, error, onSubmit, onCancel }: Props) {
  const start: TypedVariable = {
    name: editing ?? '',
    secret: initial ? initial.kind === 'Secret' : true,
    value: initial?.kind === 'Plain' ? initial.value : '',
    reference: initial?.reference,
  };
  const [typed, setTyped] = useState<TypedVariable>(draft ?? start);
  const { name, secret, value, reference } = typed;
  const set = (patch: Partial<TypedVariable>) => {
    const next = { ...typed, ...patch };
    setTyped(next);
    // Typed back to what the form began with is no change.
    const same = next.name === start.name && next.value === start.value && next.reference?.variable === start.reference?.variable && next.reference?.source === start.reference?.source;
    onDraft?.(same && (!editing || next.secret === start.secret) ? undefined : next);
  };
  const referencing = reference !== undefined;
  const title = editing ? `Edit ${editing}` : 'Add a variable';
  // The app's own database is its variable alone, so a pick made before the other databases are known still holds.
  const own = databases[0]?.ref;
  const keyOf = ({ source, variable }: PickedReference) => (source === undefined || source === own ? variable : `${source} ${variable}`);
  const choices = databases.flatMap(({ ref, label, mysql }) =>
    (mysql ? MYSQL_DATABASE_VARIABLES : DATABASE_VARIABLES).map((variable) => ({ pick: { source: ref, variable } as PickedReference, text: `${label} → ${variable}` })));
  // What is stored stays on offer, also when its database is gone or not ready.
  const stored = initial?.reference;
  if (stored && !choices.some(({ pick }) => keyOf(pick) === keyOf(stored))) choices.push({ pick: stored, text: `${stored.source ?? 'Database'} → ${stored.variable}` });

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (busy) return;
    if (reference) onSubmit({ name, kind: 'reference', variable: reference.variable, source: reference.source ?? own });
    else onSubmit({ name, kind: secret ? 'secret' : 'literal', value });
  };
  // A name that holds a credential cannot be a plain value; the form follows the name.
  const rename = (next: string) => {
    set(looksSecret(next) ? { name: next, secret: true } : { name: next });
  };

  return (
    <form aria-label={title} onSubmit={submit} className="space-y-3 rounded-lg border border-border-primary bg-surface-card p-4">
      <div className="text-sm font-semibold text-text-primary">{title}</div>
      <div className="flex flex-wrap gap-3">
        <label className={field}>Name
          <input className="inp" value={name} placeholder="API_KEY" disabled={editing !== undefined} autoComplete="off" onChange={(e) => rename(e.target.value)} />
        </label>
        <label className={field}>Value
          <input
            className="inp" type={secret && !referencing ? 'password' : 'text'} value={referencing ? '' : value} disabled={referencing}
            placeholder={initial?.kind === 'Secret' ? 'Leave empty to keep the current value' : 'Value'} autoComplete="new-password"
            onChange={(e) => set({ value: e.target.value })}
          />
        </label>
      </div>
      <label className="flex items-center gap-2 text-sm text-text-primary">
        <input type="checkbox" checked={secret && !referencing} disabled={referencing || looksSecret(name)} onChange={(e) => set({ secret: e.target.checked })} />
        Secret <span className="text-text-tertiary">(recommended, on by default)</span>
      </label>
      {name === 'PORT' && <p className="text-xs text-text-tertiary">{PORT_VARIABLE_NOTE}</p>}
      {choices.length > 0 && (
        <label className={field}>Reference a database variable
          <select className="inp" value={reference ? keyOf(reference) : ''} onChange={(e) => set({ reference: choices.find(({ pick }) => keyOf(pick) === e.target.value)?.pick })}>
            <option value="">None: use the value above</option>
            {choices.map(({ pick, text }) => <option key={keyOf(pick)} value={keyOf(pick)}>{text}</option>)}
          </select>
        </label>
      )}
      {note && <p role="status" className="text-xs text-warn-text">{note}</p>}
      {error && <p role="alert" className="break-words text-xs text-bad-text">{error}</p>}
      <div className="flex flex-wrap items-center gap-2">
        <button type="submit" className="pri" disabled={busy}>{editing ? 'Save variable' : 'Add variable'}</button>
        {onCancel && <button type="button" className="btn" onClick={onCancel}>Cancel</button>}
      </div>
      <p className="text-xs text-text-tertiary">A reference stays in sync. Point <code>DATABASE_URL</code> at this project&apos;s database and it updates if the password is reset. You never copy the connection string.</p>
    </form>
  );
}
