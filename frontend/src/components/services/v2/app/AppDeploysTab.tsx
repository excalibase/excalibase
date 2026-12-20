import { useState } from 'react';
import { Link } from 'react-router-dom';
import { apiErrorMessage, isDeployInProgress, useDeployApp, useRedeployApp, type App, type Deploy } from '../../../../api/apps';
import { isTrustRequired } from '../../../../api/trust';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { DeployReportPanel } from '../../../containers/DeployReportPanel';
import { AppGitBuilds } from '../../../containers/AppGitBuilds';
import { EnvCodeNotice } from '../../../containers/EnvCodeNotice';
import { LifecycleActions } from '../../../containers/LifecycleActions';
import { diskStopReason } from '../../../containers/appCopy';
import { appCardStatus } from '../cardStatus';
import { DiskStopBanner, RestartsBanner } from '../../../../pages/ContainerDetailPage';
import { VerifyAccountCard } from '../../../trust/VerifyAccountCard';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { DeployTable } from './DeployTable';
import { deployRows, type DeployAction, type DeployRowView } from './deployRows';
import { useAccountNames } from './useAccountNames';
import { Notice, toneText } from '../sections';

const POLL_MS = 2000;
const alertClass = 'rounded-lg border border-bad-border bg-bad-surface px-4 py-3 text-sm text-bad-text';

interface Props {
  readonly projectId: string;
  readonly app: App;
  readonly deploys: readonly Deploy[];
}

const ASK: Record<DeployAction['label'], string> = {
  Redeploy: 'Redeploy this version? It runs the same image again.',
  Retry: 'Retry this deploy? It runs the same image again.',
  'Roll back': 'Roll back to this version? It redeploys an older image with the variables as they are now. Variables are not rolled back.',
};

// Why the platform stopped the app, by kind. Only a crash loop is an alert; code loaded from outside the image has its own notice.
function StopNote({ app }: { readonly app: App }) {
  const stop = app.suspension;
  if (!stop || app.status !== 'PAUSED') return null;
  if (stop.kind === 'env-code') return null;
  if (stop.kind === 'crash-loop') {
    return (
      <p role="alert" className="text-sm text-bad-text">
        Stopped: {stop.reason}. The last successful deploy is kept. Fix the cause, then start it again.
      </p>
    );
  }
  return <p className="text-sm text-text-secondary">This app was stopped automatically: {stop.reason}. The last successful deploy is kept. Nothing is lost.</p>;
}

function LiveState({ app, deploys, canDevelop, onError }: Props & { readonly canDevelop: boolean; readonly onError: (e: unknown) => void }) {
  const status = appCardStatus(app, deploys);
  // The server refuses to start an app stopped for loading code until that is removed.
  const startable = app.suspension?.kind !== 'env-code';
  return (
    <div className="space-y-2 rounded-lg border border-border-primary bg-surface-card p-4" data-testid="app-live-state">
      <p className="text-sm"><span className={`font-semibold ${toneText[status.tone]}`}>Live state: {status.label}</span></p>
      <StopNote app={app} />
      {canDevelop && (
        <div className="flex flex-wrap items-center gap-2">
          <LifecycleActions app={app} deployed={deploys.length > 0} onError={onError} followMs={POLL_MS} showDelete={false} resumeLabel="Start app" allowStart={startable} />
        </div>
      )}
    </div>
  );
}

export function AppDeploysTab({ projectId, app, deploys }: Props) {
  const deployApp = useDeployApp(projectId, app.id);
  const nameOf = useAccountNames(projectId);
  const redeploy = useRedeployApp(projectId, app.id);
  const { canDevelop, canAdmin, isLoading: roleLoading } = useProjectRole(projectId);
  const [lifecycleError, setLifecycleError] = useState<unknown>(null);
  const [asking, setAsking] = useState<{ row: DeployRowView; action: DeployAction } | null>(null);
  const newest = deploys[0];
  const busy = deployApp.isPending || (newest !== undefined && isDeployInProgress(newest.status));
  const error = deployApp.error ?? redeploy.error ?? lifecycleError;
  const confirm = () => {
    if (asking) redeploy.mutate(asking.action.id);
    setAsking(null);
  };
  return (
    <div className="space-y-5" data-testid="app-deploys">
      <LiveState projectId={projectId} app={app} deploys={deploys} canDevelop={canDevelop} onError={setLifecycleError} />
      {!roleLoading && !canDevelop && <Notice testId="app-readonly">You are a Viewer on this project: you can read the deploys. Deploying, rolling back and starting or pausing need the Developer role.</Notice>}
      {error != null && <div role="alert" className={alertClass}>{apiErrorMessage(error, 'The change could not be made')}</div>}
      {isTrustRequired(error) && <VerifyAccountCard />}
      <DiskStopBanner reason={diskStopReason(app, newest)} />
      <EnvCodeNotice app={app} />
      <RestartsBanner app={app} />
      {newest && <DeployReportPanel deploy={newest} />}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h3 className="text-sm font-semibold text-text-primary">Deploys</h3>
          <p className="text-xs text-text-tertiary">New deploys happen when your CI pushes a new image tag, or when you press Deploy.</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Link to={`/project/${projectId}/containers/${app.id}/pipeline`} className="btn" data-testid="pipeline-link">Pipeline</Link>
          {canDevelop && <button type="button" className="btn" disabled={busy} onClick={() => deployApp.mutate()}>Deploy</button>}
        </div>
      </div>
      {deploys.length === 0
        ? <p className="text-sm text-text-secondary">No deploys yet. Press Deploy to start the app.</p>
        : <DeployTable rows={deployRows(deploys, nameOf)} canAct={canDevelop} onAct={(row, action) => setAsking({ row, action })} />}
      <p className="text-xs text-text-tertiary">Rollback redeploys an older image with the variables as they are now. Variables are not rolled back. A failed deploy never replaces the version that is live.</p>
      <AppGitBuilds projectId={projectId} appId={app.id} canDevelop={canDevelop} canAdmin={canAdmin} />
      <ConfirmModal
        open={asking !== null}
        onClose={() => setAsking(null)}
        onConfirm={confirm}
        title={asking ? `${asking.action.label} revision ${asking.row.revision}` : ''}
        message={asking ? `${ASK[asking.action.label]} (${asking.row.image})` : ''}
        confirmLabel={asking?.action.label ?? 'Confirm'}
      />
    </div>
  );
}
