import { useState } from 'react';
import { DATABASE_VARIABLES, MYSQL_DATABASE_VARIABLES } from '../../../../api/apps';
import { looksSecret } from '../../../containers/appFormModel';
import { PORT_VARIABLE_NOTE } from '../../../containers/pipelineCopy';
import type { VariableDraft } from './variableEdits';

interface Props {
  readonly editing?: string;
  readonly initial?: { readonly kind: 'Reference' | 'Secret' | 'Plain'; readonly value: string; readonly variable?: string };
  // The project's database, when it has one, so a variable can follow it.
  readonly database?: { readonly name: string; readonly mysql: boolean };
  readonly busy: boolean;
  readonly error?: string;
  readonly onSubmit: (draft: VariableDraft) => void;
  readonly onCancel?: () => void;
}

const field = 'flex min-w-0 flex-1 flex-col gap-1 text-xs text-text-tertiary';

// One form for a new variable and for changing one. Secrets are typed, sent once and never filled back in.
export function VariableForm({ editing, initial, database, busy, error, onSubmit, onCancel }: Props) {
  const [name, setName] = useState(editing ?? '');
  const [secret, setSecret] = useState(initial ? initial.kind === 'Secret' : true);
  const [value, setValue] = useState(initial?.kind === 'Plain' ? initial.value : '');
  const [reference, setReference] = useState(initial?.variable ?? '');
  const referencing = reference !== '';
  const title = editing ? `Edit ${editing}` : 'Add a variable';
  const names = database?.mysql ? MYSQL_DATABASE_VARIABLES : DATABASE_VARIABLES;

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (busy) return;
    if (referencing) onSubmit({ name, kind: 'reference', variable: reference });
    else onSubmit({ name, kind: secret ? 'secret' : 'literal', value });
  };
  // A name that holds a credential cannot be a plain value; the form follows the name.
  const rename = (next: string) => {
    setName(next);
    if (looksSecret(next)) setSecret(true);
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
            onChange={(e) => setValue(e.target.value)}
          />
        </label>
      </div>
      <label className="flex items-center gap-2 text-sm text-text-primary">
        <input type="checkbox" checked={secret && !referencing} disabled={referencing || looksSecret(name)} onChange={(e) => setSecret(e.target.checked)} />
        Secret <span className="text-text-tertiary">(recommended, on by default)</span>
      </label>
      {name === 'PORT' && <p className="text-xs text-text-tertiary">{PORT_VARIABLE_NOTE}</p>}
      {database && (
        <label className={field}>Reference a database variable
          <select className="inp" value={reference} onChange={(e) => setReference(e.target.value)}>
            <option value="">None: use the value above</option>
            {names.map((variable) => <option key={variable} value={variable}>{database.name} → {variable}</option>)}
          </select>
        </label>
      )}
      {error && <p role="alert" className="break-words text-xs text-bad-text">{error}</p>}
      <div className="flex flex-wrap items-center gap-2">
        <button type="submit" className="pri" disabled={busy}>{editing ? 'Save variable' : 'Add variable'}</button>
        {onCancel && <button type="button" className="btn" onClick={onCancel}>Cancel</button>}
      </div>
      <p className="text-xs text-text-tertiary">A reference stays in sync. Point <code>DATABASE_URL</code> at this project&apos;s database and it updates if the password is reset. You never copy the connection string.</p>
    </form>
  );
}
