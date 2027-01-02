import { isValidAppName } from './appName';
import type { App, Deploy, DeployStatus } from '../../api/apps';
import type { TierType } from '../../types';
import { parseInstant } from '../../utils/instant';

export interface TierDescription {
  label: string;
  detail: string;
  maxReplicas: number;
}

// Mirrors the server's app tier catalog; the server stays the authority and
// refuses anything outside it.
const TIERS: Record<string, TierDescription> = {
  FREE: {
    label: 'Small',
    detail: 'Up to ¼ CPU and 256 MB of memory per copy. 1 copy at most.',
    maxReplicas: 1,
  },
  STANDARD: {
    label: 'Medium',
    detail: 'Up to 1 CPU and 1 GB of memory per copy. Up to 3 copies.',
    maxReplicas: 3,
  },
  ENTERPRISE: {
    label: 'Large',
    detail: 'Up to 2 CPUs and 4 GB of memory per copy. Up to 3 copies.',
    maxReplicas: 3,
  },
};

export const TIER_ORDER: TierType[] = ['FREE', 'STANDARD', 'ENTERPRISE'];

export const describeTier = (tier: TierType): TierDescription =>
  TIERS[tier] ?? { label: tier, detail: 'Size set by the project plan.', maxReplicas: 1 };

export type Tone = 'neutral' | 'progress' | 'success' | 'error' | 'warning';

// The platform's registry keeps the images of an app's last 10 deploys and the
// running one (RegistryKeepDeploys on the server); a rollback further back is refused.
// Index matches the server only because useDeploys returns the same unfiltered, revision-desc list.
export const ROLLBACK_WINDOW = 10;

const registryOf = (image: string): string => image.split('/')[0];

// The server refuses by registry, not by source: a rollback of a git-built
// deploy runs the same platform-registry image, so it is windowed too.
export function onPlatformRegistry(deploys: Deploy[]): (deploy: Deploy) => boolean {
  const hosts = new Set(
    deploys
      .filter((deploy) => deploy.source === 'git-build')
      .map((deploy) => registryOf(deploy.image)),
  );
  return (deploy) => deploy.source === 'git-build' || hosts.has(registryOf(deploy.image));
}

export const canRollBack = (index: number, isServing: boolean, windowed: boolean): boolean =>
  !windowed || index < ROLLBACK_WINDOW || isServing;

export const DEPLOY_STATUS: Record<DeployStatus, { label: string; tone: Tone }> = {
  pending: { label: 'Queued', tone: 'progress' },
  rolling: { label: 'Rolling out', tone: 'progress' },
  succeeded: { label: 'Live', tone: 'success' },
  failed: { label: 'Failed', tone: 'error' },
  superseded: { label: 'Replaced by a newer deploy', tone: 'neutral' },
  canary: { label: 'Canary', tone: 'progress' },
  aborted: { label: 'Canary aborted', tone: 'neutral' },
};

export const wasPaused = (deploy: Deploy): boolean => deploy.status === 'aborted' && deploy.spec?.endedBy === 'pause';

// How a deploy of the history is called; one that succeeded and no longer serves was replaced.
export function deployStatus(deploy: Deploy, isServing = true): { label: string; tone: Tone } {
  if (wasPaused(deploy)) return { label: 'Stopped: the app was paused', tone: 'neutral' };
  return DEPLOY_STATUS[deploy.status === 'succeeded' && !isServing ? 'superseded' : deploy.status];
}

const LIFECYCLE_STATUS: Record<string, { label: string; tone: Tone }> = {
  PAUSING: { label: 'Pausing', tone: 'progress' },
  RESUMING: { label: 'Resuming', tone: 'progress' },
  DELETING: { label: 'Deleting', tone: 'progress' },
};

export function appDisplayStatus(app: App, lastDeploy?: Deploy): { label: string; tone: Tone } {
  const lifecycle = LIFECYCLE_STATUS[app.status];
  if (lifecycle) return lifecycle;
  if (app.replicas === 0) return { label: 'Stopped', tone: 'warning' };
  if (app.status === 'PAUSED') return { label: 'Paused', tone: 'warning' };
  switch (lastDeploy?.status) {
    case undefined:
      return { label: 'Not deployed', tone: 'neutral' };
    case 'succeeded':
    // An aborted canary never replaced the version that was serving.
    case 'aborted':
      return { label: 'Running', tone: 'success' };
    case 'canary':
      return DEPLOY_STATUS.canary;
    case 'failed':
      return { label: 'Failed', tone: 'error' };
    case 'pending':
    case 'rolling':
      return { label: 'Deploying', tone: 'progress' };
    case 'superseded':
      return DEPLOY_STATUS.superseded;
    default:
      // Only a deploy that is really moving spins.
      return { label: `Unknown (${String(lastDeploy?.status)})`, tone: 'neutral' };
  }
}

const DISK_OVER_PLAN = /disk is larger than the plan allows/;
// The reason of deploys made before a disk could only grow.
const DISK_HELD_TOO_MUCH = /disk holds more than the plan allows/;
const DISK_STOP = /disk holds more than the plan allows|the app was stopped/;
const RUNNING = new Set(['ACTIVE', 'PAUSING', 'RESUMING', 'DELETING']);

export const isAppRunning = (app: App): boolean => RUNNING.has(app.status);

// The failed deploy's reason when it stopped the app because its disk no longer fits the plan.
export function diskStopReason(app: App, lastDeploy?: Deploy): string | undefined {
  if (app.status !== 'PAUSED' || lastDeploy?.status !== 'failed') return undefined;
  const reason = lastDeploy.failureReason;
  return reason && DISK_STOP.test(reason) ? reason : undefined;
}

// Ordered: the first matching rule wins, so the specific pod reasons come
// before the broader "resolve" rules.
const FAILURE_RULES: Array<[RegExp, string]> = [
  [
    /pre-deploy command failed/,
    'The pre-deploy command failed, so nothing was switched and the previous deploy keeps serving. Fix the command or what it needs, then deploy again.',
  ],
  [
    /pre-deploy command timed out/,
    'The pre-deploy command did not finish in time, so nothing was switched and the previous deploy keeps serving. Raise its time limit or make it faster.',
  ],
  [
    /pre-deploy command could not run/,
    'The pre-deploy command could not be started, so nothing was switched and the previous deploy keeps serving.',
  ],
  [
    /pre-deploy command was interrupted/,
    'The pre-deploy command was interrupted when the platform restarted, so nothing was switched. Deploy again.',
  ],
  [
    DISK_OVER_PLAN,
    "The container's disk is larger than the plan allows, so this version was not deployed. What is on the disk is kept. Write to support.",
  ],
  [
    DISK_HELD_TOO_MUCH,
    "The container's disk holds more than the plan allows, so it was stopped. What is on the disk is kept. Write to support.",
  ],
  [
    /ImagePullBackOff|ErrImagePull/,
    'The image could not be pulled. Check the image name and tag, and that the registry allows it to be pulled.',
  ],
  [/InvalidImageName/, 'The image name is not valid.'],
  [
    /CrashLoopBackOff/,
    'The app keeps crashing right after it starts. Check that all the variables it needs are set.',
  ],
  [
    /CreateContainerConfigError/,
    'The container could not be set up, usually because a variable points at a secret that does not exist.',
  ],
  [
    /did not become ready within/,
    'The app did not become ready in time. Check that it listens on the port you set and that the health check path answers.',
  ],
  [
    /Unschedulable|no room to run the app/,
    'There is no room to run the app right now. Try again later.',
  ],
  [
    /pull credential/,
    "The credential for the image's registry could not be read. Try again, or save it again under Private registries.",
  ],
  [/no namespace to deploy into/, 'The project is not ready to run containers yet.'],
  [
    /no resolver was given/,
    'Database and secret variables cannot be supplied to containers here yet.',
  ],
  [
    /no value is stored/,
    'A secret variable has no value stored. Enter it again on the edit page, then deploy.',
  ],
  [/resolve secret/, 'A secret variable could not be read. Check where the secret is stored.'],
  [
    /resolve "/,
    "A database variable could not be resolved. Check that the project's database is running.",
  ],
];

const READ_ONLY_FILESYSTEM = /read-only file system/i;

// What a developer does about a write the read-only root refused: stock web servers write their cache and pid files.
export const READ_ONLY_HINT =
  'The app tried to write somewhere that is read-only. Its files are read-only; it can write to /tmp, /var/cache, /var/run, its disk and any VOLUME path its image declares. Point its cache, pid and temporary files there. An image that has to change its own program files when it starts cannot run here. Use another image, or build your own from it that writes those files to /tmp or to its disk.';

export const readOnlyFilesystemHint = (text?: string): string | undefined =>
  text && READ_ONLY_FILESYSTEM.test(text) ? READ_ONLY_HINT : undefined;

const REJECTED_HEALTH_CHECK = /HealthCheckRejected: the health check GET (\S+) on port \S+ answered HTTP (\d{3})/;

export function plainFailureReason(raw?: string): string {
  if (!raw) return 'The deploy failed.';
  // The server's own sentences for people already say why.
  if (raw.startsWith('Your app did not ')) return raw;
  const rejected = REJECTED_HEALTH_CHECK.exec(raw);
  if (rejected) {
    return `The app is running but answers its health check path ${rejected[1]} with HTTP ${rejected[2]}. Fix the health check path, or serve it.`;
  }
  const readOnly = readOnlyFilesystemHint(raw);
  if (readOnly) return readOnly;
  const match = FAILURE_RULES.find(([pattern]) => pattern.test(raw));
  return match ? match[1] : 'The deploy failed.';
}


export function suggestAppName(image: string): string {
  const withoutDigest = image.split('@')[0];
  const lastSegment = withoutDigest.split('/').pop() ?? '';
  const repository = lastSegment.split(':')[0];
  const name = repository
    .toLowerCase()
    .replaceAll(/[^a-z0-9]+/g, '-')
    .replaceAll(/^-+|-+$/g, '')
    .slice(0, 50);
  return isValidAppName(name) ? name : '';
}

export function formatWhen(iso?: string): string {
  if (!iso) return '';
  const date = new Date(parseInstant(iso));
  return Number.isNaN(date.getTime()) ? '' : date.toLocaleString();
}

export interface RestartSummary {
  readonly short: string;
  readonly detail: string;
}

function lastStop(reason?: string, exitCode?: number): { short: string; detail: string } {
  if (reason === 'OOMKilled') {
    return {
      short: 'out of memory',
      detail: 'It ran out of its memory limit and was killed. Lower its memory use, or write to support.',
    };
  }
  if (reason) {
    const code = exitCode === undefined ? '' : ` (${exitCode})`;
    return { short: `exited${code}`, detail: 'It exited on its own; its logs show what it printed before it stopped.' };
  }
  return { short: 'restarting', detail: 'Its logs show what it printed before it stopped.' };
}

// restartSummary says an app the runtime restarted is not running smoothly,
// though its status reads ACTIVE (EXC-651).
export function restartSummary(app: Pick<App, 'restarts'>): RestartSummary | undefined {
  const restarts = app.restarts;
  if (!restarts || restarts.count <= 0) return undefined;
  const stop = lastStop(restarts.lastReason, restarts.lastExitCode);
  const times = restarts.count === 1 ? 'once' : `${restarts.count} times`;
  const when = restarts.lastAt ? `, last at ${formatWhen(restarts.lastAt)}` : '';
  const reason = restarts.lastReason ? ` (${restarts.lastReason})` : '';
  return {
    short: `${restarts.count} ${restarts.count === 1 ? 'restart' : 'restarts'} · ${stop.short}`,
    detail: `This container restarted ${times} since its current deploy started it${reason}${when}. ${stop.detail}`,
  };
}
