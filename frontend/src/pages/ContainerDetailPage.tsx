import { useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { Pencil, Rocket, Workflow } from 'lucide-react';
import {
  apiErrorMessage,
  useApp,
  useAppFollowsDeploys,
  useDeployApp,
  useDeploys,
  useRedeployApp,
  type App,
  type Deploy,
  type EnvVar,
} from '../api/apps';
import {
  deployStatus,
  appDisplayStatus,
  describeTier,
  diskStopReason,
  formatWhen,
  plainFailureReason,
  restartSummary,
} from '../components/containers/appCopy';
import { DeployReportPanel } from '../components/containers/DeployReportPanel';
import { currentDeploy } from '../components/containers/currentDeploy';
import { PausedDeployNote } from '../components/containers/PausedDeployNote';
import { ReplacesNote } from '../components/containers/ReplacesNote';
import { DeployPolicyCard } from '../components/containers/DeployPolicyCard';
import { DeployHistory } from '../components/containers/DeployHistory';
import { AppAddressLink, AppDomains, HostCertificateBadge } from '../components/containers/AppDomains';
import { useCustomDomainsEnabled } from '../hooks/useDeploymentMode';
import { isTrustRequired } from '../api/trust';
import { VerifyAccountCard } from '../components/trust/VerifyAccountCard';
import { CrashLoopNotice } from '../components/containers/CrashLoopNotice';
import { EnvCodeNotice } from '../components/containers/EnvCodeNotice';
import { LifecycleActions } from '../components/containers/LifecycleActions';
import { AppLogs } from '../components/containers/AppLogs';
import { AppDiskCard } from '../components/containers/AppDiskCard';
import { AppGitBuilds } from '../components/containers/AppGitBuilds';
import { useProjectRole } from '../hooks/useProjectRole';
import {
  ContainersHeader,
  HostingGate,
  Spinner,
  ToneBadge,
  primaryButton,
  secondaryButton,
} from '../components/containers/ContainerBits';

const DEFAULT_POLL_MS = 2000;
const MASK = '••••••••';

export function CurrentDeploy({ deploy }: { readonly deploy?: Deploy }) {
  if (!deploy) return null;
  const status = deployStatus(deploy);
  const checking = deploy.status === 'pending' && deploy.spec?.report?.preDeploy?.status === 'running';
  return (
    <div
      className="bg-surface-card border border-border-primary rounded-lg p-4 mb-4"
      data-testid="current-deploy"
    >
      <div className="flex items-center justify-between gap-3">
        <p className="text-sm text-text-primary">
          Revision {deploy.revision} ·{' '}
          <span className="font-mono text-text-secondary">{deploy.image}</span>
        </p>
        <span data-testid="current-deploy-status">
          <ToneBadge label={checking ? 'Running pre-deploy command' : status.label} tone={status.tone} />
        </span>
      </div>
      {deploy.status === 'failed' && (
        <div className="mt-3 space-y-1" data-testid="current-deploy-reason">
          <p className="text-sm text-red-400">{plainFailureReason(deploy.failureReason)}</p>
          {deploy.failureReason && (
            <p className="text-xs font-mono text-text-tertiary break-all">
              Details: {deploy.failureReason}
            </p>
          )}
        </div>
      )}
      <DeployReportPanel deploy={deploy} />
    </div>
  );
}

export function DiskStopBanner({ reason }: { readonly reason?: string }) {
  if (!reason) return null;
  return (
    <div
      role="status"
      className="mb-4 rounded-lg border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-sm text-amber-400 space-y-1"
      data-testid="disk-stopped-banner"
    >
      <p className="font-medium">
        This container was stopped because its disk holds more than the plan allows.
      </p>
      <p className="text-xs">{reason}</p>
    </div>
  );
}

function describeVar(v: EnvVar): string {
  if (v.kind === 'reference' && v.reference) {
    return `Linked to database ${v.reference.sourceName} (${v.reference.variable})`;
  }
  if (v.kind === 'secret') return `${MASK} secret, set`;
  // A plain value is not a secret: show it, or say it is hidden from this role.
  return v.value ?? 'Hidden for your role';
}

// The Service is named after the app, so the project's apps use these (EXC-524, EXC-525).
export function internalAddresses(app: App): string {
  const tcp = (app.internalPorts ?? []).map((p) => `${app.name}:${p.port}`);
  return (app.internal ? tcp : [`http://${app.name}`, ...tcp]).join(', ');
}

// The wanted number of copies, and what runs beside it when the two differ.
function describeCopies({ replicas, runningReplicas, replicasApplyAtNextDeploy }: App) {
  const running = runningReplicas === undefined ? '' : `${runningReplicas} running now`;
  if (replicasApplyAtNextDeploy) {
    return `${replicas} (${running ? `${running}; ` : ''}the change applies at the next new deploy, not when you go back to an old one)`;
  }
  if (replicas === 0) return '0 (stopped)';
  return running && runningReplicas !== replicas ? `${replicas} (${running})` : String(replicas);
}

export function Settings({ app }: { readonly app: App }) {
  const size = describeTier(app.tier);
  const rows: Array<[string, string]> = [
    ['Port', app.internal ? 'None (internal service, no public URL)' : String(app.port)],
    ['Inside the project', internalAddresses(app)],
    ['Copies', describeCopies(app)],
    ['Size', `${size.label}: ${size.detail}`],
    ['Health check', app.healthCheckPath || 'None'],
  ];
  if (app.args && app.args.length > 0) rows.push(['Start command', app.args.join(' ')]);
  return (
    <dl className="bg-surface-card border border-border-primary rounded-lg divide-y divide-border-primary">
      {rows.map(([label, value]) => (
        <div key={label} className="flex gap-4 px-4 py-2.5 text-sm">
          <dt className="w-32 text-text-tertiary flex-shrink-0">{label}</dt>
          <dd
            className="text-text-primary"
            data-testid={label === 'Inside the project' ? 'app-internal-address' : undefined}
          >
            {value}
          </dd>
        </div>
      ))}
    </dl>
  );
}

export function Variables({ env }: { readonly env: EnvVar[] }) {
  if (env.length === 0) return <p className="text-sm text-text-tertiary">No variables.</p>;
  return (
    <ul className="bg-surface-card border border-border-primary rounded-lg divide-y divide-border-primary">
      {env.map((v) => (
        <li
          key={v.name}
          className="flex gap-4 px-4 py-2.5 text-sm"
          data-testid={`env-view-${v.name}`}
        >
          <span className="w-48 font-mono text-text-primary truncate flex-shrink-0">{v.name}</span>
          <span className="text-text-secondary">{describeVar(v)}</span>
        </li>
      ))}
    </ul>
  );
}

function Detail({
  projectId,
  appId,
  pollIntervalMs,
}: {
  readonly projectId: string;
  readonly appId: string;
  readonly pollIntervalMs: number;
}) {
  const { data: app, isLoading, error } = useApp(projectId, appId);
  const { data: deploys = [] } = useDeploys(projectId, appId, pollIntervalMs);
  useAppFollowsDeploys(projectId, appId, currentDeploy(deploys));
  const deployApp = useDeployApp(projectId, appId);
  const redeploy = useRedeployApp(projectId, appId);
  const [lifecycleError, setLifecycleError] = useState<unknown>(null);
  const customDomains = useCustomDomainsEnabled();
  const { canDevelop, canAdmin } = useProjectRole(projectId);

  if (isLoading) return <Spinner />;
  if (error || !app) {
    return (
      <div role="alert" className="text-sm text-red-400 py-6">
        {apiErrorMessage(error, 'Could not load this container')}
      </div>
    );
  }

  const newest = currentDeploy(deploys);
  const status = appDisplayStatus(app, newest);
  const actionError = deployApp.error ?? redeploy.error ?? lifecycleError;

  return (
    <>
      <ContainersHeader
        title={app.name}
        subtitle={app.image}
        actions={
          <>
            <ToneBadge {...status} testId="container-status" />
            <Link
              to={`/project/${projectId}/containers/${appId}/edit`}
              className={secondaryButton}
              data-testid="edit-button"
            >
              <Pencil className="w-4 h-4" /> Edit
            </Link>
            <Link
              to={`/project/${projectId}/containers/${appId}/pipeline`}
              className={secondaryButton}
              data-testid="pipeline-link"
            >
              <Workflow className="w-4 h-4" /> Pipeline
            </Link>
            <button
              type="button"
              onClick={() => deployApp.mutate()}
              disabled={deployApp.isPending}
              className={primaryButton}
              data-testid="deploy-button"
            >
              <Rocket className="w-4 h-4" /> Deploy
            </button>
            <LifecycleActions
              app={app}
              deployed={newest !== undefined}
              onError={setLifecycleError}
              followMs={pollIntervalMs}
            />
          </>
        }
      />
      {app.url && (
        <p className="mb-4 text-sm flex flex-wrap items-center gap-2">
          <AppAddressLink url={app.url} projectId={projectId} appId={appId} linkClassName="text-purple-400 hover:underline" />
          {customDomains && <HostCertificateBadge projectId={projectId} appId={appId} />}
        </p>
      )}
      {actionError && (
        <div
          role="alert"
          className="mb-4 rounded-lg border border-red-500/30 bg-red-500/10 px-4 py-3 text-sm text-red-400"
        >
          {apiErrorMessage(
            actionError,
            lifecycleError
              ? 'The container could not be changed'
              : 'The deploy could not be started',
          )}
        </div>
      )}
      {isTrustRequired(actionError) && <div className="mb-4"><VerifyAccountCard /></div>}
      <DiskStopBanner reason={diskStopReason(app, newest)} />
      <CrashLoopNotice app={app} canStart={canDevelop} onError={setLifecycleError} />
      <EnvCodeNotice app={app} />
      <RestartsBanner app={app} />
      <CurrentDeploy deploy={newest} />
      {canDevelop && <div className="mb-4"><ReplacesNote current={newest} /></div>}
      <div className="mb-4"><PausedDeployNote newest={newest} canDevelop={canDevelop} busy={redeploy.isPending} onDeploy={redeploy.mutate} /></div>
      <div className="grid gap-6 lg:grid-cols-2 mb-6">
        <section className="space-y-2">
          <h4 className="text-sm font-semibold text-text-primary">Settings</h4>
          <Settings app={app} />
        </section>
        <section className="space-y-2">
          <h4 className="text-sm font-semibold text-text-primary">Variables</h4>
          <Variables env={app.env} />
        </section>
      </div>
      <div className="mb-6">
        <DeployPolicyCard app={app} canEdit={canDevelop} />
      </div>
      {app.disk && (
        <div className="mb-6">
          <AppDiskCard app={{ ...app, disk: app.disk }} />
        </div>
      )}
      <div className="mb-6">
        <AppLogs projectId={projectId} appId={appId} />
      </div>
      {customDomains && (
        <div className="mb-6">
          <AppDomains projectId={projectId} appId={appId} />
        </div>
      )}
      <AppGitBuilds projectId={projectId} appId={appId} canDevelop={canDevelop} canAdmin={canAdmin} />
      <section className="space-y-2">
        <h4 className="text-sm font-semibold text-text-primary">Deployments</h4>
        <div className="bg-surface-card border border-border-primary rounded-lg">
          <DeployHistory
            deploys={deploys}
            redeploying={redeploy.isPending}
            onRedeploy={(id) => redeploy.mutate(id)}
          />
        </div>
        {newest?.finishedAt && (
          <p className="text-xs text-text-tertiary">
            Last finished {formatWhen(newest.finishedAt)}
          </p>
        )}
      </section>
    </>
  );
}

export function ContainerDetailPage({
  pollIntervalMs = DEFAULT_POLL_MS,
}: {
  readonly pollIntervalMs?: number;
}) {
  const { projectId = '', appId = '' } = useParams<{ projectId: string; appId: string }>();
  return (
    <div data-testid="container-detail-page">
      <Link
        to={`/project/${projectId}/containers`}
        className="text-xs text-text-tertiary hover:text-text-primary"
      >
        ← Containers
      </Link>
      <div className="mt-3">
        <HostingGate>
          <Detail projectId={projectId} appId={appId} pollIntervalMs={pollIntervalMs} />
        </HostingGate>
      </div>
    </div>
  );
}

// A container the runtime restarted still reads ACTIVE; this says why it is
// not running smoothly (EXC-651).
export function RestartsBanner({ app }: { readonly app: App }) {
  const restarts = restartSummary(app);
  if (!restarts) return null;
  return (
    <div
      className="mb-4 rounded-lg border border-amber-500/30 bg-amber-500/10 px-4 py-3 text-sm text-amber-400"
      data-testid="container-restarts"
    >
      {restarts.detail}
    </div>
  );
}
