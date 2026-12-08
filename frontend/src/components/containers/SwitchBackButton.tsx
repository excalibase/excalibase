import { useEffect, useRef, useState } from 'react';
import { Undo2 } from 'lucide-react';
import { apiErrorMessage, useApp, useSwitchBackApp, type Deploy } from '../../api/apps';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { useProjectRole } from '../../hooks/useProjectRole';
import { primaryButton, secondaryButton } from './ContainerBits';

// The deploy to go back to, when this deploy serves, its old copies are still warm and the window is open.
export function warmDeployId(deploy: Deploy, now = Date.now()): string | null {
  const strategy = deploy.spec?.report?.strategy;
  if (deploy.status !== 'succeeded' || strategy?.phase !== 'standby') return null;
  if (!strategy.standbyDeployId || !strategy.standbyUntil) return null;
  return Date.parse(strategy.standbyUntil) > now ? strategy.standbyDeployId : null;
}

// The deploy to run again, when this deploy still reports a standby whose window has passed: its copies are gone,
// so going back means redeploying that version (EXC-918).
export function restartableDeployId(deploy: Deploy, now = Date.now()): string | null {
  const strategy = deploy.spec?.report?.strategy;
  if (deploy.status !== 'succeeded' || strategy?.phase !== 'standby') return null;
  if (!strategy.standbyDeployId || !strategy.standbyUntil) return null;
  return Date.parse(strategy.standbyUntil) <= now ? strategy.standbyDeployId : null;
}

// Switch back: one click, behind a confirm, sends all traffic to the previous version while it is warm.
export function SwitchBackButton({ deploy }: { readonly deploy: Deploy }) {
  const { enabled } = useFeatureEnabled('app_blue_green');
  const { canDevelop } = useProjectRole(deploy.projectId);
  const switchBack = useSwitchBackApp(deploy.projectId, deploy.appId);
  const app = useApp(deploy.projectId, deploy.appId);
  const [asking, setAsking] = useState(false);
  const askRef = useRef<HTMLButtonElement>(null);
  const cancelRef = useRef<HTMLButtonElement>(null);
  const wasAsking = useRef(false);
  // Focus follows the question: onto Cancel (the safe answer) when it opens, back to the button when it closes.
  useEffect(() => {
    if (asking) cancelRef.current?.focus();
    else if (wasAsking.current) askRef.current?.focus();
    wasAsking.current = asking;
  }, [asking]);
  const warm = warmDeployId(deploy);
  const restart = restartableDeployId(deploy);
  if (!enabled || !canDevelop) return null;
  if (!warm && restart) {
    return <RestartPrevious deploy={deploy} deployId={restart} />;
  }
  if (!warm) return null;
  const until = new Date(deploy.spec?.report?.strategy?.standbyUntil ?? '').toLocaleTimeString();
  return (
    <fieldset className="space-y-2 m-0 min-w-0 border-0 p-0" aria-label="Switch back to the previous version" data-testid="switch-back">
      {!asking && (
        <button
          ref={askRef}
          type="button"
          className={secondaryButton}
          disabled={switchBack.isPending}
          onClick={() => setAsking(true)}
          data-testid="switch-back-ask"
        >
          <Undo2 className="w-3.5 h-3.5" /> Switch back
        </button>
      )}
      {asking && (
        <div className="flex items-center justify-between gap-3 rounded-lg border border-purple-500/30 bg-purple-500/5 px-3 py-2">
          <p className="text-sm text-text-primary">
            Send all traffic back to the previous version now? This version stays warm until {until},
            so you can switch again. Database changes this version made are not undone: switch back only
            if the previous version works with the database as it is now.
            {app.data?.autoDeploy && ' Auto-deploy stays off until you set the image again.'}
          </p>
          <div className="flex items-center gap-2 flex-shrink-0">
            <button
              ref={cancelRef}
              type="button"
              className={secondaryButton}
              onClick={() => setAsking(false)}
              data-testid="switch-back-cancel"
            >
              Cancel
            </button>
            <button
              type="button"
              className={primaryButton}
              disabled={switchBack.isPending}
              onClick={() => {
                setAsking(false);
                switchBack.mutate(warm);
              }}
              data-testid="switch-back-confirm"
            >
              Switch back
            </button>
          </div>
        </div>
      )}
      {switchBack.error != null && (
        <p role="alert" className="text-sm text-red-400" data-testid="switch-back-error">
          {apiErrorMessage(switchBack.error, 'Could not switch back')}
        </p>
      )}
    </fieldset>
  );
}

// After the window: the previous version is not running any more, so this redeploys it. It says so, and that it is slower.
function RestartPrevious({ deploy, deployId }: { readonly deploy: Deploy; readonly deployId: string }) {
  const switchBack = useSwitchBackApp(deploy.projectId, deploy.appId);
  const [asking, setAsking] = useState(false);
  return (
    <fieldset className="space-y-2 m-0 min-w-0 border-0 p-0" aria-label="Run the previous version again" data-testid="restart-previous">
      {!asking && (
        <button
          type="button"
          className={secondaryButton}
          disabled={switchBack.isPending}
          onClick={() => setAsking(true)}
          data-testid="restart-previous-ask"
        >
          <Undo2 className="w-3.5 h-3.5" /> Run the previous version again
        </button>
      )}
      {asking && (
        <div className="flex items-center justify-between gap-3 rounded-lg border border-purple-500/30 bg-purple-500/5 px-3 py-2">
          <p className="text-sm text-text-primary">
            The previous version is no longer running: its standby window has ended. This redeploys it as a new
            deploy, so it starts new copies and goes through the same checks as any deploy. That is slower than a
            switch back and can fail like any deploy; this version keeps serving until the new copies are ready.
            Database changes this version made are not undone.
          </p>
          <div className="flex items-center gap-2 flex-shrink-0">
            <button type="button" className={secondaryButton} onClick={() => setAsking(false)} data-testid="restart-previous-cancel">
              Cancel
            </button>
            <button
              type="button"
              className={primaryButton}
              disabled={switchBack.isPending}
              onClick={() => {
                setAsking(false);
                switchBack.mutate({ deployId, allowRestart: true });
              }}
              data-testid="restart-previous-confirm"
            >
              Redeploy it
            </button>
          </div>
        </div>
      )}
      {switchBack.error != null && (
        <p role="alert" className="text-sm text-red-400" data-testid="restart-previous-error">
          {apiErrorMessage(switchBack.error, 'Could not redeploy the previous version')}
        </p>
      )}
    </fieldset>
  );
}
