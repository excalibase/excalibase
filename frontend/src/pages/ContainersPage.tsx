import { Link, useParams } from 'react-router-dom';
import { APPS_STAGE } from '../utils/stage';
import { useApps, useDeploys, type App } from '../api/apps';
import { useAppHostingEnabled } from '../hooks/useDeploymentMode';
import { appDisplayStatus, formatWhen, restartSummary } from '../components/containers/appCopy';
import { currentDeploy } from '../components/containers/currentDeploy';
import { RegistryCredentials } from '../components/containers/RegistryCredentials';
import {
  ContainersHeader,
  HostingGate,
  Spinner,
  ToneBadge,
  primaryButton,
  secondaryButton,
} from '../components/containers/ContainerBits';
import { AppAddressLink } from '../components/containers/AppDomains';
import { ReadFailed } from '../components/containers/ReadFailed';
import { RoleReason } from '../components/shared/RoleGate';
import { useProjectGate } from '../hooks/useProjectGate';

const LIST_POLL_MS = 5000;
// Enough to find the deploy that runs behind some that were refused.
const DEPLOYS_READ = 5;

function ContainerRow({ projectId, app }: { readonly projectId: string; readonly app: App }) {
  const { data: deploys, isLoading } = useDeploys(projectId, app.id, LIST_POLL_MS, DEPLOYS_READ);
  const last = currentDeploy(deploys ?? []);
  const status = appDisplayStatus(app, last);
  const restarts = restartSummary(app);

  return (
    <div
      className="flex flex-wrap items-center justify-between gap-4 rounded-lg border border-border-primary bg-bg-secondary px-4 py-3"
      data-testid={`container-row-${app.id}`}
    >
      <div className="min-w-0 space-y-0.5">
        <Link
          to={`/project/${projectId}/containers/${app.id}`}
          className="text-sm font-medium text-text-primary hover:text-accent-primary-hover"
        >
          {app.name}
        </Link>
        <p className="text-xs font-mono text-text-tertiary truncate">{app.image}</p>
        {app.url && (
          <AppAddressLink
            url={app.url}
            projectId={projectId}
            appId={app.id}
            linkClassName="text-xs text-accent-primary-hover hover:underline"
          />
        )}
      </div>
      <div className="flex items-center gap-4 flex-shrink-0">
        <span
          className="text-xs text-text-secondary"
          data-testid={`container-last-deploy-${app.id}`}
        >
          {last
            ? `Revision ${last.revision} · ${formatWhen(last.createdAt)}`
            : !isLoading && 'Never deployed'}
        </span>
        {restarts && (
          <span title={restarts.detail}>
            <ToneBadge label={restarts.short} tone="warning" testId={`container-restarts-${app.id}`} />
          </span>
        )}
        {!isLoading && <ToneBadge {...status} testId={`container-status-${app.id}`} />}
      </div>
    </div>
  );
}

function EmptyState({ projectId }: { readonly projectId: string }) {
  const { allowed: canCreate } = useProjectGate(projectId, 'developer', 'adding a container');
  return (
    <div
      className="rounded-lg border border-dashed border-border-secondary px-4 py-8 text-center"
      data-testid="containers-empty"
    >
      <p className="text-sm font-medium text-text-primary">No containers yet</p>
      <p className="mx-auto mt-2 max-w-lg text-sm text-text-secondary">
        A container runs your own container image beside this project, on a public URL. It uses the
        size your project's plan includes, so there is nothing extra to choose. You only need an
        image and the port it listens on.
      </p>
      {canCreate && <div className="mt-5 flex justify-center gap-2">
        <Link to={`/project/${projectId}/containers/new`} className={primaryButton}>
          New container
        </Link>
        <Link to={`/project/${projectId}/containers/templates`} className={secondaryButton}>
          Start from a template
        </Link>
      </div>}
    </div>
  );
}

function ContainersList({ projectId }: { readonly projectId: string }) {
  const { data: apps, error, refetch } = useApps(projectId);

  if (error) return <ReadFailed what="The containers" error={error} onRetry={() => { void refetch(); }} />;
  // A paused retry is neither loading nor failed; only a real answer is empty.
  if (!apps) return <Spinner />;
  if (apps.length === 0) return <EmptyState projectId={projectId} />;
  return (
    <div className="space-y-2" data-testid="containers-list">
      {apps.map((app) => (
        <ContainerRow key={app.id} projectId={projectId} app={app} />
      ))}
    </div>
  );
}

export function ContainersPage() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const { enabled } = useAppHostingEnabled();
  const { allowed: canCreate } = useProjectGate(projectId, 'developer', 'adding a container');
  return (
    <div data-testid="containers-page">
      <ContainersHeader
        title="Containers"
        mark={APPS_STAGE}
        subtitle="Run your own container image next to this project's database."
        actions={
          enabled && canCreate && (
            <>
              <Link
                to={`/project/${projectId}/containers/templates`}
                className={secondaryButton}
                data-testid="containers-templates"
              >
                Templates
              </Link>
              <Link
                to={`/project/${projectId}/containers/new`}
                className={primaryButton}
                data-testid="containers-new"
              >
                New
              </Link>
            </>
          )
        }
      />
      <HostingGate>
        <RoleReason projectId={projectId} need="developer" what="adding a container" />
        <ContainersList projectId={projectId} />
        <RegistryCredentials projectId={projectId} />
      </HostingGate>
    </div>
  );
}
