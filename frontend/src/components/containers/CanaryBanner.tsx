import { useEffect, useRef, useState } from 'react';
import { apiErrorMessage, useApp, useEndCanary, type Deploy } from '../../api/apps';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { useProjectRole } from '../../hooks/useProjectRole';
import { primaryButton, secondaryButton } from './ContainerBits';

// A running canary (EXC-919): its share of traffic, when it ends by itself, and Promote and Abort. Abort is
// always offered, so a canary left running after the install switched canary deploys off can still be stopped.
export function CanaryBanner({ deploy }: { readonly deploy: Deploy }) {
  const { enabled: promoteOffered } = useFeatureEnabled('app_canary');
  const { enabled: metered } = useFeatureEnabled('creditburn');
  const { enabled: surgeBilled } = useFeatureEnabled('app_surge_billing');
  const { canDevelop } = useProjectRole(deploy.projectId);
  const end = useEndCanary(deploy.projectId, deploy.appId);
  const app = useApp(deploy.projectId, deploy.appId);
  // The app version on screen when Promote was asked: the one the promote is made at.
  const [asking, setAsking] = useState<number | null>(null);
  const cancelRef = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (asking !== null) cancelRef.current?.focus();
  }, [asking]);
  if (deploy.status !== 'canary') return null;
  const strategy = deploy.spec?.report?.strategy;
  const until = strategy?.canaryUntil ? new Date(strategy.canaryUntil).toLocaleTimeString() : '';
  const copies = strategy?.canaryCopies ?? 1;
  const promoting = strategy?.phase === 'promoting';
  return (
    <div
      className="space-y-2 rounded-lg border border-amber-500/30 bg-amber-500/5 px-3 py-2"
      data-testid="canary-banner"
    >
      <p className="text-sm text-text-primary">
        Canary: the new version takes about {strategy?.canaryPercent ?? '?'}% of the traffic, from{' '}
        {copies} {copies === 1 ? 'copy' : 'copies'} beside the ones that serve.
        {promoting &&
          " It is being promoted: its copies grow to the app's count, then all traffic moves to it. Abort still stops it."}
        {!promoting && until && ` Unless promoted, it is aborted by itself at ${until}.`} A visitor&apos;s open
        connection stays on the copy it reached.
        {metered && surgeBilled && ' Its extra copies are billed to your credit while they run.'}
      </p>
      {strategy?.promoteError && (
        <p className="text-sm text-red-400" data-testid="canary-promote-failed">
          The last promote did not finish: {strategy.promoteError}.
        </p>
      )}
      {canDevelop && (asking === null || promoting) && (
        <div className="flex items-center gap-2">
          {promoteOffered && !promoting && (
            <button
              type="button"
              className={primaryButton}
              disabled={end.isPending || app.data === undefined}
              onClick={() => setAsking(app.data?.version ?? null)}
              data-testid="canary-promote-ask"
            >
              Promote
            </button>
          )}
          <button
            type="button"
            className={secondaryButton}
            disabled={end.isPending}
            onClick={() => end.mutate({ deployId: deploy.id, action: 'abort' })}
            data-testid="canary-abort"
          >
            Abort
          </button>
        </div>
      )}
      {canDevelop && asking !== null && !promoting && (
        <div className="flex items-center justify-between gap-3">
          <p className="text-sm text-text-primary">
            Send all traffic to the new version? Its copies grow to the app&apos;s count first; the
            old version stays warm afterwards so you can switch back.
          </p>
          <div className="flex items-center gap-2 flex-shrink-0">
            <button
              ref={cancelRef}
              type="button"
              className={secondaryButton}
              onClick={() => setAsking(null)}
              data-testid="canary-promote-cancel"
            >
              Cancel
            </button>
            <button
              type="button"
              className={primaryButton}
              disabled={end.isPending}
              onClick={() => {
                setAsking(null);
                end.mutate({ deployId: deploy.id, action: 'promote', version: asking });
              }}
              data-testid="canary-promote-confirm"
            >
              Promote
            </button>
          </div>
        </div>
      )}
      {end.error != null && (
        <p role="alert" className="text-sm text-red-400" data-testid="canary-error">
          {apiErrorMessage(end.error, 'The canary could not be ended')}
        </p>
      )}
    </div>
  );
}
