import { useState } from 'react';
import { apiErrorMessage, useDeleteApp, type App, type PendingLifecycle } from '../../../../api/apps';
import { useLifecycleFollow } from '../../../containers/LifecycleActions';
import { Field } from '../add/Field';

interface Props {
  readonly app: App;
  readonly onDeleted: () => void;
}

// Deleting is a typed-name confirmation, as for a project. An app with a disk is only deleted with that disk erased.
export function DeleteAppCard({ app, onDeleted }: Props) {
  const hasDisk = app.disk !== undefined;
  const remove = useDeleteApp(app.projectId, app.id, hasDisk);
  const [typed, setTyped] = useState('');
  const [error, setError] = useState<unknown>(null);
  const { pending, start } = useLifecycleFollow(app, 2000, setError, onDeleted);
  const busy = remove.isPending || pending !== null;
  const run = () => {
    setError(null);
    remove.mutate(undefined, { onSuccess: (accepted: PendingLifecycle) => start(accepted), onError: setError });
  };
  return (
    <section aria-labelledby="app-delete" className="space-y-3 rounded-lg border border-bad-border bg-surface-card p-4">
      <h3 id="app-delete" className="text-sm font-semibold text-bad-text">Delete this app</h3>
      <p className="text-sm text-text-secondary">
        Removes the app, its deploy history and its domains. The database and other services stay. This cannot be undone.
        {hasDisk && ' Every file on its disk is erased.'}
      </p>
      <Field id="app-delete-name" label={`Type ${app.name} to confirm`}>
        <input id="app-delete-name" className="inp" value={typed} placeholder={app.name} autoComplete="off" onChange={(e) => setTyped(e.target.value)} />
      </Field>
      {error != null && <p role="alert" className="break-words text-xs text-bad-text">{apiErrorMessage(error, 'The app was not deleted')}</p>}
      {pending && <output className="block text-xs text-text-secondary">Deleting… this can take a few minutes</output>}
      <button type="button" className="dng" disabled={busy || typed !== app.name} onClick={run}>Delete app</button>
    </section>
  );
}
