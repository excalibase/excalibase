import { useState } from 'react';
import { apiErrorMessage, useUpdateApp, type App } from '../../../../api/apps';
import { useDatabaseOptions } from '../../../../api/projectDatabases';
import { useInstance } from '../../../../hooks/useProvisioning';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { Notice, headRow, tableClass, tableWrap, td, th } from '../sections';
import { SharedVariablesCard } from './SharedVariablesCard';
import { VariableForm } from './VariableForm';
import { draftKey, useVariableDrafts } from './variableDrafts';
import { addVariable, describeVariables, editVariable, removeVariable, type EditResult, type VariableDraft } from './variableEdits';

interface Props {
  readonly projectId: string;
  readonly app: App;
}

const storedReference = (app: App, name: string) => {
  const reference = app.env.find((variable) => variable.name === name)?.reference;
  return reference && { source: reference.sourceName || undefined, variable: reference.variable };
};

const link = 'text-accent-primary-hover hover:underline';

export function AppVariablesTab({ projectId, app }: Props) {
  const { canDevelop, isLoading: roleLoading } = useProjectRole(projectId);
  const { data: instance } = useInstance(projectId);
  const update = useUpdateApp(projectId, app.id);
  const [editing, setEditing] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  // A new key empties the add form after a save, so a secret typed there does not linger.
  const [formKey, setFormKey] = useState(0);
  const databases = useDatabaseOptions(projectId, instance);
  const databaseName = databases[0]?.ref;
  const key = draftKey(projectId, app.id);
  const kept = useVariableDrafts((state) => state.typed[key]);
  const keep = useVariableDrafts((state) => state.keep);
  const rows = describeVariables(app.env);

  const save = (result: EditResult, done: () => void) => {
    if ('error' in result) {
      setError(result.error);
      return;
    }
    setError(null);
    // The promise, not mutate's callbacks: those are dropped when the tab is left before the answer, and the text stayed.
    update.mutateAsync({ ...result.submission, version: app.version })
      .then(done, (err: unknown) => setError(apiErrorMessage(err, 'The variable was not saved')));
  };
  const add = (draft: VariableDraft) => save(addVariable(app, draft, databaseName), () => { keep(key, undefined); setFormKey((k) => k + 1); });
  const edit = (name: string, draft: VariableDraft) => save(editVariable(app, name, draft, databaseName), () => setEditing(null));
  const remove = () => {
    const name = deleting;
    setDeleting(null);
    if (name) save(removeVariable(app, name, databaseName), () => undefined);
  };
  const editingRow = rows.find((r) => r.name === editing);

  return (
    <div className="space-y-4" data-testid="app-variables">
      <p className="text-sm text-text-secondary">Changes apply on the next deploy. Values are secret by default: they are hidden here.</p>
      {!roleLoading && !canDevelop && <Notice testId="app-readonly">You are a Viewer on this project: you can read the variables. Changing them needs the Developer role.</Notice>}
      {rows.length === 0 && <p className="text-sm text-text-secondary">No variables yet. This app starts with none of its own.</p>}
      {rows.length > 0 && (
        <div className={tableWrap}>
          <table className={tableClass} aria-label="Variables">
            <thead><tr className={headRow}><th className={th}>Name</th><th className={th}>Value</th><th className={th}>Kind</th><th className={th} /></tr></thead>
            <tbody>
              {rows.map((row) => (
                <tr key={row.name}>
                  <td className={td}><code>{row.name}</code></td>
                  <td className={`${td} break-all`}>{row.value}</td>
                  <td className={td}><span className="rounded-md border border-border-secondary bg-bg-tertiary px-2 py-0.5 text-xs">{row.kind}</span></td>
                  <td className={`${td} whitespace-nowrap text-right`}>
                    {canDevelop && (
                      <>
                        <button type="button" className={link} aria-label={`Edit ${row.name}`} onClick={() => { setError(null); setEditing(row.name); }}>Edit</button>{' '}
                        <button type="button" className="text-bad-text hover:underline" aria-label={`Delete ${row.name}`} onClick={() => setDeleting(row.name)}>Delete</button>
                      </>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {canDevelop && editingRow && (
        <VariableForm
          key={editingRow.name} editing={editingRow.name} databases={databases} busy={update.isPending} error={error ?? undefined}
          initial={{ kind: editingRow.kind, value: editingRow.value, reference: storedReference(app, editingRow.name) }}
          onSubmit={(draft) => edit(editingRow.name, draft)} onCancel={() => { setEditing(null); setError(null); }}
        />
      )}
      {canDevelop && !editingRow && <VariableForm key={formKey} databases={databases} draft={kept} onDraft={(typed) => keep(key, typed)} busy={update.isPending} error={error ?? undefined} onSubmit={add} />}
      {!canDevelop && error && <p role="alert" className="text-xs text-bad-text">{error}</p>}
      <SharedVariablesCard projectId={projectId} />
      <ConfirmModal
        open={deleting !== null} onClose={() => setDeleting(null)} onConfirm={remove} confirmLabel="Delete variable" destructive
        title={`Delete ${deleting ?? ''}`} message={`Delete the variable ${deleting ?? ''}? The app stops receiving it from the next deploy.`}
      />
    </div>
  );
}
