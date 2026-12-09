import { useState } from 'react';
import { apiErrorMessage, useApp } from '../../api/apps';
import {
  useAppPreviewSettings,
  useSetAppPreviewVariables,
  type PreviewVariable,
} from '../../api/appPreviews';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { Spinner, primaryButton, secondaryButton } from './ContainerBits';

interface Props {
  readonly projectId: string;
  readonly appId: string;
  readonly canAdmin: boolean;
}

const input =
  'bg-surface-input border border-border-primary rounded px-2 py-1 text-sm text-text-primary';

const describe = (variable: PreviewVariable) =>
  variable.from === 'app' ? 'shared from the app' : `own ${variable.kind ?? 'literal'}`;

// A preview of a pull request runs untrusted code, so it starts with none of the app's variables; every one
// it gets is listed here, and a change reaches a preview at its next push.
export function AppPreviewVariables(props: Props) {
  const { enabled } = useFeatureEnabled('apppreviews');
  return enabled ? <Editor {...props} /> : null;
}

function Editor({ projectId, appId, canAdmin }: Props) {
  const { data: app } = useApp(projectId, appId);
  const { data: settings, error } = useAppPreviewSettings(projectId, appId, true);
  const save = useSetAppPreviewVariables(projectId, appId);
  const [name, setName] = useState('');
  const [from, setFrom] = useState<'app' | 'own-literal' | 'own-secret'>('own-literal');
  const [value, setValue] = useState('');
  if (error) return null;
  if (!settings) return <Spinner />;
  const held = settings.variables ?? [];
  const sharesASecret =
    from === 'app' &&
    app?.env?.some((variable) => variable.name === name && variable.kind === 'secret') === true;
  const send = (next: PreviewVariable[]) => save.mutate(next);
  const add = () => {
    const added: PreviewVariable =
      from === 'app'
        ? { name, from: 'app' }
        : { name, from: 'own', kind: from === 'own-secret' ? 'secret' : 'literal', value };
    send([...held.filter((variable) => variable.name !== name), added]);
    setName('');
    setValue('');
  };
  return (
    <section id="app-preview-variables" className="space-y-2" data-testid="app-preview-variables">
      <h4 className="text-sm font-semibold text-text-primary">Preview variables</h4>
      <p className="text-xs text-amber-400">
        A preview runs a pull request&apos;s code, so it gets none of this app&apos;s variables
        unless you share one here. Share only values that are safe if that code reads them. A
        preview reaches the project&apos;s database only if an Admin turns on database access below.
        Changes apply to a preview at its next push.
      </p>
      {held.length === 0 && <p className="text-sm text-text-tertiary">No preview variables.</p>}
      <ul className="divide-y divide-border-primary">
        {held.map((variable) => (
          <li key={variable.name} className="flex items-center justify-between py-1.5 text-sm">
            <span className="text-text-primary">
              {variable.name}{' '}
              <span className="text-xs text-text-tertiary">{describe(variable)}</span>
            </span>
            {canAdmin && (
              <button
                type="button"
                className={secondaryButton}
                disabled={save.isPending}
                aria-label={`Remove ${variable.name}`}
                onClick={() => send(held.filter((kept) => kept.name !== variable.name))}
              >
                Remove
              </button>
            )}
          </li>
        ))}
      </ul>
      {canAdmin && (
        <div className="flex flex-wrap items-end gap-2">
          <input
            className={input}
            placeholder="NAME"
            aria-label="Variable name"
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <select
            className={input}
            aria-label="Where the value comes from"
            value={from}
            onChange={(e) => setFrom(e.target.value as typeof from)}
          >
            <option value="own-literal">Own value</option>
            <option value="own-secret">Own secret</option>
            <option value="app">Share the app&apos;s</option>
          </select>
          {from !== 'app' && (
            <input
              className={input}
              placeholder="value"
              aria-label="Variable value"
              type={from === 'own-secret' ? 'password' : 'text'}
              value={value}
              onChange={(e) => setValue(e.target.value)}
            />
          )}
          <button
            type="button"
            className={primaryButton}
            disabled={save.isPending || name === ''}
            onClick={add}
          >
            Add
          </button>
        </div>
      )}
      {canAdmin && sharesASecret && (
        <p className="text-xs text-red-400" data-testid="app-preview-secret-warning">
          This production secret&apos;s value will be readable by pull request code.
        </p>
      )}
      {save.error && (
        <p role="alert" className="text-xs text-red-400">
          {apiErrorMessage(save.error, 'The preview variables could not be saved')}
        </p>
      )}
    </section>
  );
}
