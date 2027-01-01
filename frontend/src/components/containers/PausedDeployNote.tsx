import type { Deploy } from '../../api/apps';
import { wasPaused } from './appCopy';

interface Props {
  readonly newest?: Deploy;
  readonly canDevelop: boolean;
  readonly busy: boolean;
  readonly onDeploy: (deployId: string) => void;
}

// A pause ended the newest deploy. Starting the app brings back the copies it had, so the deploy is for a person to ask again.
export function PausedDeployNote({ newest, canDevelop, busy, onDeploy }: Props) {
  if (!newest || !wasPaused(newest)) return null;
  return (
    <p className="text-sm text-text-secondary" data-testid="paused-deploy-note">
      Revision {newest.revision} was not fully deployed, because the app was paused.
      {canDevelop && (
        <>
          {' '}
          <button type="button" className="text-accent-primary-hover hover:underline disabled:opacity-50" disabled={busy} onClick={() => onDeploy(newest.id)}>
            Deploy it now
          </button>
        </>
      )}
    </p>
  );
}
