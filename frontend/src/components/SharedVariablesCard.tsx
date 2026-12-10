import { useState } from 'react';
import { Eye, EyeOff, KeyRound, Loader2, Pencil, X } from 'lucide-react';
import {
  useDeleteSharedVariable,
  useSetSharedVariable,
  useSharedVariables,
  type SharedVariable,
} from '../api/sharedVariables';
import { useAppHostingEnabled } from '../hooks/useDeploymentMode';
import { serverErrorMessage } from '../utils/serverError';
import { Button } from './Button';

const REFERENCE = '${{ shared.NAME }}';
const VALID_NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;
const MASK = '••••••••';

interface VariableRowProps {
  readonly variable: SharedVariable;
  readonly canChange: boolean;
  readonly valuesVisible: boolean;
  readonly onReplace: (name: string) => void;
  readonly onRemove: (name: string) => void;
}

function VariableRow({ variable, canChange, valuesVisible, onReplace, onRemove }: VariableRowProps) {
  const [shown, setShown] = useState(false);
  const { name } = variable;
  return (
    <li className="flex items-center justify-between gap-3 px-3 py-2">
      <code className="font-mono text-xs text-text-primary">{name}</code>
      <span className="flex items-center gap-2">
        {valuesVisible && (
          <>
            <code className="font-mono text-xs text-text-secondary break-all" data-testid={`shared-variable-value-${name}`}>
              {shown ? variable.value : MASK}
            </code>
            <button
              type="button"
              onClick={() => setShown(!shown)}
              aria-label={`${shown ? 'Hide' : 'Show'} ${name}`}
              className="p-1 text-text-tertiary hover:text-text-primary"
            >
              {shown ? <EyeOff className="w-3.5 h-3.5" /> : <Eye className="w-3.5 h-3.5" />}
            </button>
          </>
        )}
        {canChange && (
          <>
            <button
              type="button"
              onClick={() => onReplace(name)}
              aria-label={`Replace ${name}`}
              className="p-1 text-text-tertiary hover:text-text-primary"
            >
              <Pencil className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              onClick={() => onRemove(name)}
              aria-label={`Remove ${name}`}
              className="p-1 text-text-tertiary hover:text-red-400"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </>
        )}
      </span>
    </li>
  );
}

interface FormProps {
  readonly projectId: string;
  readonly name: string;
  readonly onNameChange: (name: string) => void;
}

function SetVariableForm({ projectId, name, onNameChange }: FormProps) {
  const set = useSetSharedVariable(projectId);
  const [value, setValue] = useState('');
  const trimmed = name.trim();
  const nameInvalid = trimmed !== '' && !VALID_NAME.test(trimmed);
  const ready = trimmed !== '' && !nameInvalid && value !== '' && !set.isPending;

  const submit = (event: React.FormEvent) => {
    event.preventDefault();
    if (!ready) return;
    set.mutate({ name: trimmed, value }, { onSuccess: () => { onNameChange(''); setValue(''); } });
  };

  return (
    <form onSubmit={submit} className="space-y-2">
      <div className="flex items-start gap-2">
        <div className="flex-1">
          <label htmlFor="shared-variable-name" className="block text-xs text-text-secondary mb-1">Name</label>
          <input
            id="shared-variable-name"
            value={name}
            onChange={(event) => onNameChange(event.target.value)}
            placeholder="STRIPE_KEY"
            autoComplete="off"
            spellCheck={false}
            className="w-full px-3 py-1.5 bg-bg-tertiary border border-border-primary rounded-lg text-sm font-mono text-text-primary"
          />
        </div>
        <div className="flex-1">
          <label htmlFor="shared-variable-value" className="block text-xs text-text-secondary mb-1">Value</label>
          <input
            id="shared-variable-value"
            type="password"
            value={value}
            onChange={(event) => setValue(event.target.value)}
            autoComplete="off"
            spellCheck={false}
            className="w-full px-3 py-1.5 bg-bg-tertiary border border-border-primary rounded-lg text-sm font-mono text-text-primary"
          />
        </div>
      </div>
      {nameInvalid && (
        <p className="text-xs text-red-400" data-testid="shared-variables-name-hint">
          A name starts with a letter or underscore and holds letters, digits and underscores.
        </p>
      )}
      <Button type="submit" size="sm" disabled={!ready} className="flex items-center gap-1">
        {set.isPending && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
        Save variable
      </Button>
      {set.isError && (
        <p role="alert" className="text-xs text-red-400 break-words">
          {serverErrorMessage(set.error, 'The variable was not saved')}
        </p>
      )}
    </form>
  );
}

function RemoveConfirm({ projectId, name, onDone }: { readonly projectId: string; readonly name: string; readonly onDone: () => void }) {
  const remove = useDeleteSharedVariable(projectId);
  return (
    <div className="mb-3 rounded-md border border-amber-500/30 bg-amber-500/10 p-3 text-xs text-text-primary" data-testid="shared-variables-confirm">
      <p>
        Remove <code>{name}</code>? Apps that still use <code>{`\${{ shared.${name} }}`}</code> will fail their next deploy
        until the variable is set again.
      </p>
      <div className="mt-2 flex gap-2">
        <Button size="sm" variant="danger" disabled={remove.isPending} onClick={() => remove.mutate(name, { onSuccess: onDone })}>
          Remove variable
        </Button>
        <Button size="sm" variant="secondary" onClick={onDone}>Cancel</Button>
      </div>
      {remove.isError && (
        <p role="alert" className="mt-2 text-red-400 break-words">{serverErrorMessage(remove.error, 'The variable was not removed')}</p>
      )}
    </div>
  );
}

// SharedVariablesCard lists and edits the project's shared variables. A value is a secret: it is masked
// until shown, and a Viewer is given the names only by the server.
export function SharedVariablesCard({ projectId }: { readonly projectId: string }) {
  const shared = useSharedVariables(projectId);
  const [draftName, setDraftName] = useState('');
  const [removing, setRemoving] = useState<string | null>(null);
  const data = shared.data;

  return (
    <div className="rounded-lg border border-border-primary bg-surface-card p-4" data-testid="shared-variables-card">
      <h4 className="flex items-center gap-2 text-sm font-medium text-text-primary mb-2">
        <KeyRound className="w-4 h-4" /> Shared variables
      </h4>
      <p className="text-xs text-text-secondary mb-3">
        Values several apps in this project can use. An app takes one by writing <code>{REFERENCE}</code> in a
        variable's value, for example <code>{'STRIPE_KEY = ${{ shared.STRIPE_KEY }}'}</code>. Nothing is added to
        an app that does not, and an app's own variable of the same name is never replaced. An app picks the value
        up at its next deploy or restart; a deploy that names a variable that does not exist fails.
      </p>
      {shared.isLoading && <Loader2 className="w-4 h-4 animate-spin" />}
      {shared.isError && (
        <p className="text-xs text-red-400" data-testid="shared-variables-error">
          {serverErrorMessage(shared.error, 'The shared variables could not be read')}
        </p>
      )}
      {data && (
        <>
          {data.variables.length === 0 ? (
            <p className="text-xs text-text-tertiary mb-3" data-testid="shared-variables-empty">No shared variables yet.</p>
          ) : (
            <ul className="mb-3 divide-y divide-border-primary rounded-md border border-border-primary" data-testid="shared-variables-list">
              {data.variables.map((variable) => (
                <VariableRow
                  key={variable.name}
                  variable={variable}
                  canChange={data.canChange}
                  valuesVisible={data.valuesVisible}
                  onReplace={setDraftName}
                  onRemove={setRemoving}
                />
              ))}
            </ul>
          )}
          {!data.valuesVisible && (
            <p className="text-xs text-text-tertiary mb-3" data-testid="shared-variables-names-only">
              Values are hidden for your role: a Developer or above sees them.
            </p>
          )}
          {removing && <RemoveConfirm projectId={projectId} name={removing} onDone={() => setRemoving(null)} />}
          {data.canChange && <SetVariableForm projectId={projectId} name={draftName} onNameChange={setDraftName} />}
        </>
      )}
    </div>
  );
}

// SharedVariablesSection shows the card only where the installation hosts apps.
export function SharedVariablesSection({ projectId }: { readonly projectId: string }) {
  const { enabled } = useAppHostingEnabled();
  if (!enabled) return null;
  return (
    <div className="mb-8">
      <SharedVariablesCard projectId={projectId} />
    </div>
  );
}
