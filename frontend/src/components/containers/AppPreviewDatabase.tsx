import { useState } from 'react';
import { apiErrorMessage } from '../../api/apps';
import { useAppPreviewSettings, useSetAppPreviewDatabase } from '../../api/appPreviews';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { Spinner, primaryButton, secondaryButton } from './ContainerBits';

interface Props {
  readonly projectId: string;
  readonly appId: string;
  readonly canAdmin: boolean;
}

// A preview runs a pull request's code, so reading the project's database is an Admin's opt-in, off until chosen.
export function AppPreviewDatabase(props: Props) {
  const { enabled } = useFeatureEnabled('apppreviews');
  return enabled ? <Card {...props} /> : null;
}

function Card({ projectId, appId, canAdmin }: Props) {
  const { data: settings, error } = useAppPreviewSettings(projectId, appId, true);
  const save = useSetAppPreviewDatabase(projectId, appId);
  const [confirming, setConfirming] = useState(false);
  if (error) return null;
  if (!settings) return <Spinner />;
  const on = settings.databaseRead === true;
  const choose = (enabled: boolean) => {
    save.mutate(enabled, { onSettled: () => setConfirming(false) });
  };
  return (
    <section id="app-preview-database" className="space-y-2" data-testid="app-preview-database">
      <h4 className="text-sm font-semibold text-text-primary">Database access for previews</h4>
      <p className="text-sm text-text-secondary">
        {on ? 'Database access is on.' : 'Database access is off.'}
      </p>
      <p className="text-xs text-text-tertiary">
        When on, each preview gets a read-only login of its own to this project&apos;s database
        (Postgres only). It is dropped when the preview is removed or this is turned off.
      </p>
      {canAdmin && confirming && !on && (
        <div className="space-y-2" data-testid="app-preview-database-warning">
          <p className="text-xs text-amber-400">
            Previews run code from pull requests. With this on, that code could read all data the
            read-only login can read. It cannot write to tables, but a function marked SECURITY
            DEFINER runs with its owner&apos;s rights, so the code can change data through any such
            function in this project. When the database has a replica, previews read from the
            replica and cannot write at all.
          </p>
          <div className="flex gap-2">
            <button
              type="button"
              className={primaryButton}
              disabled={save.isPending}
              onClick={() => choose(true)}
            >
              Turn on database access
            </button>
            <button
              type="button"
              className={secondaryButton}
              disabled={save.isPending}
              onClick={() => setConfirming(false)}
            >
              Cancel
            </button>
          </div>
        </div>
      )}
      {canAdmin && !confirming && (
        <button
          type="button"
          className={on ? secondaryButton : primaryButton}
          disabled={save.isPending}
          onClick={() => (on ? choose(false) : setConfirming(true))}
        >
          {on ? 'Turn off' : 'Turn on'}
        </button>
      )}
      {save.error && (
        <p role="alert" className="text-xs text-red-400">
          {apiErrorMessage(save.error, 'Database access could not be changed')}
        </p>
      )}
    </section>
  );
}
