import { isDeployInProgress, type Deploy } from '../../api/apps';

const endedAt = (deploy: Deploy): number => (deploy.finishedAt ? Date.parse(deploy.finishedAt) : 0);

// The deploy that says how the app is, of a history with the newest first. Mostly the newest one. But a deploy that was
// refused leaves the one before it running, and that one may go live after it (EXC-1530).
export function currentDeploy(deploys: readonly Deploy[]): Deploy | undefined {
  const newest = deploys[0];
  const running = deploys.find((deploy) => isDeployInProgress(deploy.status));
  if (running || newest?.status !== 'failed') return running ?? newest;
  return deploys.find((deploy) => deploy.status === 'succeeded' && endedAt(deploy) > endedAt(newest)) ?? newest;
}
