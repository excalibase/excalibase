import { ServerlessExperimental } from './ServerlessExperimental';
import { refusalMessage, useSetServerless, type ClusterSettings } from '../api/clusterSettings';

const buttonClass =
  'px-3 py-1.5 bg-accent-primary hover:opacity-90 text-white text-xs font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed';

interface ClusterServerlessProps {
  readonly projectId: string;
  readonly settings: ClusterSettings;
  readonly busy: boolean;
}

// ClusterServerless is the choice between a database that sleeps when idle and
// one that always runs (EXC-996). The price is the same. It renders nothing
// where the platform or this database cannot sleep.
export function ClusterServerless({ projectId, settings, busy }: ClusterServerlessProps) {
  const change = useSetServerless(projectId);
  if (!settings.serverlessOffered) return null;
  const target = !settings.serverless;
  return (
    <div data-testid="serverless-card">
      <p data-testid="serverless-readout">
        <span className="text-text-primary font-medium">
          {settings.serverless ? 'Serverless' : 'Always-on'}
        </span>
        :{' '}
        {settings.serverless
          ? 'sleeps after a period without use and wakes on the next connection, which takes a few seconds'
          : 'runs all the time and answers at once'}
        . The price is the same either way.
      </p>
      <ServerlessExperimental />
      {settings.canChange && (
        <div className="mt-2">
          <button
            type="button"
            className={buttonClass}
            disabled={busy || change.isPending}
            onClick={() => change.mutate(target)}
            data-testid="serverless-switch-btn"
          >
            {target ? 'Make serverless' : 'Make always-on'}
          </button>
        </div>
      )}
      {change.isError && (
        <p className="text-color-error mt-1" data-testid="serverless-error">
          {refusalMessage(change.error)}
        </p>
      )}
    </div>
  );
}
