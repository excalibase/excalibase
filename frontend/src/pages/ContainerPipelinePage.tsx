import { Link, useParams } from 'react-router-dom';
import { APPS_STAGE } from '../utils/stage';
import {
  apiErrorMessage,
  useApp,
  useAppFollowsDeploys,
  useDeploys,
  useRedeployApp,
} from '../api/apps';
import { AppLogs } from '../components/containers/AppLogs';
import { AutoDeployCard } from '../components/containers/AutoDeployCard';
import { CiSetup } from '../components/containers/CiSetup';
import { ContainersHeader, HostingGate, Spinner } from '../components/containers/ContainerBits';
import { ReadFailed } from '../components/containers/ReadFailed';
import { Alert } from '../components/ui/v2/PageParts';
import { currentDeploy } from '../components/containers/currentDeploy';
import { PausedDeployNote } from '../components/containers/PausedDeployNote';
import { ReplacesNote } from '../components/containers/ReplacesNote';
import { PipelineDeploys } from '../components/containers/PipelineDeploys';
import { RoleGate } from '../components/shared/RoleGate';

const DEFAULT_POLL_MS = 2000;

function Pipeline({
  projectId,
  appId,
  pollIntervalMs,
}: {
  readonly projectId: string;
  readonly appId: string;
  readonly pollIntervalMs: number;
}) {
  const { data: app, isLoading, error, refetch } = useApp(projectId, appId);
  const { data: deploys = [] } = useDeploys(projectId, appId, pollIntervalMs);
  const redeploy = useRedeployApp(projectId, appId);
  useAppFollowsDeploys(projectId, appId, currentDeploy(deploys));

  if (isLoading) return <Spinner />;
  if (error || !app) return <ReadFailed what="This container" error={error} onRetry={() => { void refetch(); }} />;
  const current = currentDeploy(deploys);

  return (
    <>
      <ContainersHeader title={`${app.name} pipeline`} subtitle={app.image} mark={APPS_STAGE} />
      {redeploy.error && (
        <Alert>{apiErrorMessage(redeploy.error, 'The deploy could not be started')}</Alert>
      )}
      <section className="space-y-2 mb-6">
        <h2 className="text-sm font-semibold text-text-primary">Deploys</h2>
        <ReplacesNote current={current} />
        <PausedDeployNote newest={current} canDevelop={false} busy={redeploy.isPending} onDeploy={redeploy.mutate} />
        <div className="rounded-lg border border-border-primary bg-bg-secondary">
          <RoleGate projectId={projectId} need="developer" what="redeploying" className="block min-w-0">
            <PipelineDeploys deploys={deploys} busy={redeploy.isPending} onRedeploy={(id) => redeploy.mutate(id)} />
          </RoleGate>
        </div>
      </section>
      <section className="space-y-2 mb-6">
        <h2 className="text-sm font-semibold text-text-primary">Auto-deploy</h2>
        <AutoDeployCard app={app} />
      </section>
      <section className="space-y-2 mb-6">
        <h2 className="text-sm font-semibold text-text-primary">Deploy from CI</h2>
        <CiSetup projectId={projectId} appId={appId} image={app.image} />
      </section>
      <AppLogs projectId={projectId} appId={appId} />
    </>
  );
}

export function ContainerPipelinePage({
  pollIntervalMs = DEFAULT_POLL_MS,
}: {
  readonly pollIntervalMs?: number;
}) {
  const { projectId = '', appId = '' } = useParams<{ projectId: string; appId: string }>();
  return (
    <div data-testid="container-pipeline-page">
      <Link
        to={`/project/${projectId}/containers/${appId}`}
        className="text-xs text-text-tertiary hover:text-accent-primary-hover"
      >
        ← Container
      </Link>
      <div className="mt-3">
        <HostingGate>
          <Pipeline projectId={projectId} appId={appId} pollIntervalMs={pollIntervalMs} />
        </HostingGate>
      </div>
    </div>
  );
}
