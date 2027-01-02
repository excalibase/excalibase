import { useCallback, useEffect } from 'react';
import { useMutation, useQueries, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { api } from './client';
import { deletionPoll, forgetApp, noteDeletion, withDeletions } from './appDeletions';
import { timedOut, tookTooLong } from '../utils/requestTimeout';
import { serverErrorStatus } from '../utils/serverError';
import type { TierType } from '../types';
import { parseInstant } from '../utils/instant';
import { useAppHostingEnabled } from '../hooks/useDeploymentMode';

export type VarKind = 'literal' | 'reference' | 'secret';

export const DATABASE_VARIABLES = [
  'DATABASE_URL',
  'PGHOST',
  'PGPORT',
  'PGDATABASE',
  'PGUSER',
  'PGPASSWORD',
] as const;

// A MySQL project's database (ADR 0041) offers these instead of the PG ones.
export const MYSQL_DATABASE_VARIABLES = [
  'DATABASE_URL',
  'MYSQL_HOST',
  'MYSQL_PORT',
  'MYSQL_DATABASE',
  'MYSQL_USER',
  'MYSQL_PASSWORD',
  // The project CA as PEM text, so the app can verify the server (EXC-589).
  'MYSQL_SSL_CA',
] as const;

export interface ReferenceTarget {
  sourceKind: 'database';
  sourceName: string;
  variable: string;
}

export interface SecretRef {
  // Sent by the server only on the way in: an app it answers with never names the path.
  path?: string;
  key: string;
}

export interface EnvVar {
  name: string;
  kind: VarKind;
  value?: string;
  reference?: ReferenceTarget;
  secret?: SecretRef;
}

// One persistent disk a container keeps across restarts, redeploys and pauses.
export interface AppDisk {
  mountPath: string;
  // Whole mebibytes or gibibytes, such as "500Mi" or "10Gi".
  size: string;
  generation?: number;
}

// A measurement of the disk. usedBytes and filesystemBytes are absent until a
// deploy has created it.
export interface AppDiskStatus {
  mountPath: string;
  size: string;
  sizeBytes: number;
  usedBytes?: number;
  filesystemBytes?: number;
  planMax: string;
  planMaxBytes: number;
  overPlan: boolean;
  measuredAt?: string;
}

export interface App {
  id: string;
  projectId: string;
  name: string;
  image: string;
  env: EnvVar[];
  port: number;
  // An internal service (EXC-525) has no HTTP port (0) and no public URL.
  internal?: boolean;
  // Raw TCP ports only this project's apps reach, with its private network on (EXC-525).
  internalPorts?: InternalPort[];
  healthCheckPath?: string;
  // Replace the image's CMD; $(NAME) is filled from the app's variables (EXC-526).
  args?: string[];
  // Runs once in a one-off container of the new image before a deploy switches (EXC-907).
  preDeployCommand?: string[];
  // Seconds; absent is the default.
  preDeployTimeoutSeconds?: number;
  deployTimeoutSeconds?: number;
  // How a deploy reaches traffic, and how long a blue-green switch keeps the old copies warm (EXC-918).
  deployStrategy?: DeployStrategy;
  standbyMinutes?: number;
  // A canary's share of traffic (1 to 50, 0 = one copy) and how long it runs before it is aborted (EXC-919).
  canaryPercent?: number;
  canaryHoldMinutes?: number;
  replicas: number;
  // Copies serving now, on a single app's reads; a changed number runs from the next deploy.
  runningReplicas?: number;
  replicasApplyAtNextDeploy?: boolean;
  disk?: AppDisk;
  tier: TierType;
  status: string;
  // Why the last pause, resume or deletion did not complete (EXC-523).
  lifecycleFailure?: LifecycleFailure;
  // Why the platform stopped the app, while it stays stopped for that reason (EXC-839).
  suspension?: AppSuspension;
  // It ran before a project deletion paused it, and nobody has started, deployed or paused it since (EXC-1373).
  stoppedByDeletion?: boolean;
  // That deletion was scheduled: from then on the platform never starts the app.
  leftForOwner?: boolean;
  // The image watcher deploys the tag's new digest when it moves (EXC-542).
  autoDeploy?: boolean;
  imageWatch?: ImageWatch;
  // The digest the last deploy by tag resolved the image to.
  resolvedDigest?: string;
  version: number;
  createdAt: string;
  updatedAt: string;
  // Not served yet; shown as soon as the API starts returning it.
  url?: string;
  // Live from the runtime: an app it restarted still reads ACTIVE (EXC-651).
  restarts?: AppRestarts;
}

export interface AppRestarts {
  count: number;
  lastReason?: string;
  lastExitCode?: number;
  lastAt?: string;
}

export type LifecycleOperation = 'pause' | 'resume' | 'deletion';

export interface AppSuspension {
  kind: string;
  // Reads as the end of "Stopped:", e.g. "kept crashing (11 restarts in the last hour)".
  reason: string;
  restarts: number;
  windowMinutes: number;
  at: string;
}

export interface LifecycleFailure {
  operation: string;
  reason: string;
  at: string;
}

export interface ImageWatch {
  digest?: string;
  checkedAt: string;
  error?: string;
}

// canary: a few new copies take a share of the traffic until a promote or an abort (EXC-919).
export type DeployStatus =
  'pending' | 'rolling' | 'succeeded' | 'failed' | 'superseded' | 'canary' | 'aborted';

// Where a deploy was asked for: Studio, the API (CI or a script), the image watcher, or a git build.
export type DeploySource = 'studio' | 'api' | 'image-watcher' | 'git-build';

export type PreDeployStatus = 'running' | 'succeeded' | 'failed' | 'timed-out';
export type RollbackOutcome =
  'previous-kept' | 'restored' | 'restore-failed' | 'nothing-to-restore' | 'nothing-switched';

export interface PreDeployRun {
  status: PreDeployStatus;
  startedAt: string;
  finishedAt?: string;
  timeoutSeconds: number;
  exitCode?: number;
  output?: string;
}

export type DeployStrategy = '' | 'rolling' | 'blue-green' | 'canary';

// How a deploy reached traffic (EXC-918): the kind it ran as, where it is, and why a strategy was not used.
export interface StrategyReport {
  kind: 'rolling' | 'blue-green' | 'canary';
  phase?: 'preparing' | 'standby' | 'switched' | 'retired' | 'aborted' | 'canary' | 'promoting';
  standbyUntil?: string;
  // The deploy whose copies stay warm in the other slot: the one a switch back goes to.
  standbyDeployId?: string;
  // When traffic was last sent back to this deploy inside its window.
  switchedBackAt?: string;
  unavailable?: string;
  // A canary (EXC-919): its share, its copies, when it is aborted unless promoted, and why it ended unpromoted.
  canaryPercent?: number;
  canaryCopies?: number;
  canaryUntil?: string;
  abortReason?: string;
  // Why the last promote did not finish, or finished without its route.
  promoteError?: string;
}

// How a deploy went beyond its status (EXC-907): where it stopped, what the
// pre-deploy command printed, the new copies' last log lines, and what became of the previous deploy.
export interface DeployReport {
  stage?: 'pre-deploy' | 'prepare' | 'rollout';
  preDeploy?: PreDeployRun;
  logTail?: string;
  // The image could not be fetched at first and is being fetched again (EXC-1549).
  imageRetry?: boolean;
  // The app runs and nothing answers on its port so far (EXC-1593).
  portNotice?: { port: number; imagePorts?: number[]; message: string };
  rollback?: { outcome: RollbackOutcome; detail?: string };
  // How long an app with a disk served nothing while its one writer was swapped (EXC-917).
  switch?: { gapMillis: number };
  strategy?: StrategyReport;
}

export interface Deploy {
  id: string;
  appId: string;
  projectId: string;
  revision: number;
  // What ran: the reference pinned to its digest when it was deployed by tag.
  image: string;
  // The reference as named, and the digest it resolved to.
  imageRef?: string;
  digest?: string;
  source?: DeploySource;
  commitSha?: string;
  redeployOf?: string;
  // On the newest deploy when it put an earlier version back and the settings still name another (EXC-1624).
  settingsNote?: string;
  status: DeployStatus;
  failureReason?: string;
  // endedBy 'pause': the app was paused before this deploy was finished (EXC-1595). Any other aborted deploy is a canary.
  spec?: { report?: DeployReport; endedBy?: 'pause' };
  createdBy: string;
  createdAt: string;
  finishedAt?: string;
}

export interface InternalPort {
  port: number;
  protocol: 'TCP';
}

export interface AppInput {
  name: string;
  image: string;
  port: number;
  internal: boolean;
  internalPorts: InternalPort[];
  replicas: number;
  healthCheckPath: string;
  env: EnvVar[];
  disk?: AppDisk;
  // Replaces the image's CMD; left out to run the image as built.
  args?: string[];
}

export interface SecretValue {
  name: string;
  value: string;
}

export interface AppSubmission {
  input: AppInput;
  secrets: SecretValue[];
}

// The app was written but one of its secret values was not. Carries the app so
// the caller can move on to editing it instead of creating it twice.
// A pause, resume or deletion the app records as not completed.
export class LifecycleFailedError extends Error {}

export class PartialSaveError extends Error {
  readonly app: App;
  readonly secretName: string;

  constructor(app: App, secretName: string, cause: unknown) {
    super(
      `The container was saved, but the secret ${secretName} was not: ${apiErrorMessage(cause, 'the server refused it')}`,
    );
    this.app = app;
    this.secretName = secretName;
  }
}

export const isDeployInProgress = (status: DeployStatus): boolean =>
  status === 'pending' || status === 'rolling';

// The API answers refusals as {"error": "..."}; anything else is a network or
// client failure and is reported as such.
export function apiErrorMessage(err: unknown, fallback: string): string {
  if (err instanceof PartialSaveError || err instanceof LifecycleFailedError) return err.message;
  const response = (err as { response?: { data?: { error?: unknown } } } | null)?.response;
  const message = response?.data?.error;
  if (typeof message === 'string' && message.trim() !== '') return message;
  if (timedOut(err)) return tookTooLong(fallback);
  if (!response) return `${fallback}: the server could not be reached.`;
  return fallback;
}

const appsBase = (projectId: string) => `/projects/${projectId}/apps`;
const appsKey = (projectId: string) => ['apps', projectId] as const;
const appKey = (projectId: string, appId: string) => ['apps', projectId, appId] as const;
const deploysKey = (projectId: string, appId: string) =>
  ['apps', projectId, appId, 'deploys'] as const;
const diskKey = (projectId: string, appId: string) => ['apps', projectId, appId, 'disk'] as const;

export const listApps = async (projectId: string): Promise<App[]> =>
  (await api.get<App[]>(`${appsBase(projectId)}/`)).data;

export const getApp = async (projectId: string, appId: string): Promise<App> =>
  (await api.get<App>(`${appsBase(projectId)}/${appId}`)).data;

export const createApp = async (projectId: string, input: AppInput): Promise<App> =>
  (await api.post<App>(`${appsBase(projectId)}/`, input)).data;

export const updateApp = async (
  projectId: string,
  appId: string,
  version: number,
  input: AppInput,
): Promise<App> =>
  (
    await api.patch<App>(`${appsBase(projectId)}/${appId}`, input, {
      headers: { 'If-Match': String(version) },
    })
  ).data;

export const setAutoDeploy = async (
  projectId: string,
  appId: string,
  version: number,
  autoDeploy: boolean,
): Promise<App> =>
  (
    await api.patch<App>(
      `${appsBase(projectId)}/${appId}`,
      { autoDeploy },
      {
        headers: { 'If-Match': String(version) },
      },
    )
  ).data;

export interface DeployPolicy {
  preDeployCommand: string[];
  preDeployTimeoutSeconds: number;
  deployTimeoutSeconds: number;
  // Sent only when the install offers blue-green.
  deployStrategy?: DeployStrategy;
  standbyMinutes?: number;
  canaryPercent?: number;
  canaryHoldMinutes?: number;
}

export const setDeployPolicy = async (
  projectId: string,
  appId: string,
  version: number,
  policy: DeployPolicy,
): Promise<App> =>
  (
    await api.patch<App>(`${appsBase(projectId)}/${appId}`, policy, {
      headers: { 'If-Match': String(version) },
    })
  ).data;

// Write-only: the response confirms the value is set and never carries it.
export const setAppSecret = async (
  projectId: string,
  appId: string,
  secret: SecretValue,
): Promise<void> => {
  await api.put(`${appsBase(projectId)}/${appId}/secrets/${encodeURIComponent(secret.name)}`, {
    value: secret.value,
  });
};

async function storeSecrets(projectId: string, app: App, secrets: SecretValue[]): Promise<App> {
  for (const secret of secrets) {
    try {
      await setAppSecret(projectId, app.id, secret);
    } catch (err) {
      throw new PartialSaveError(app, secret.name, err);
    }
  }
  return app;
}

export const listDeploys = async (
  projectId: string,
  appId: string,
  limit?: number,
): Promise<Deploy[]> => {
  const query = limit ? `?limit=${limit}` : '';
  const { data } = await api.get<Deploy[]>(`${appsBase(projectId)}/${appId}/deploys${query}`);
  return [...data].sort((a, b) => b.revision - a.revision);
};

export const deployApp = async (projectId: string, appId: string): Promise<Deploy> =>
  (await api.post<Deploy>(`${appsBase(projectId)}/${appId}/deploy`)).data;

export const redeployApp = async (
  projectId: string,
  appId: string,
  deployId: string,
): Promise<Deploy> =>
  (await api.post<Deploy>(`${appsBase(projectId)}/${appId}/deploys/${deployId}/redeploy`)).data;

// Ends a canary (EXC-919): a promote at the app's version makes it serve everything, an abort sends all back.
export const promoteCanary = async (
  projectId: string,
  appId: string,
  deployId: string,
  version: number,
): Promise<Deploy> =>
  (
    await api.post<Deploy>(
      `${appsBase(projectId)}/${appId}/deploys/${deployId}/promote`,
      undefined,
      {
        headers: { 'If-Match': String(version) },
      },
    )
  ).data;

export const abortCanary = async (
  projectId: string,
  appId: string,
  deployId: string,
): Promise<Deploy> =>
  (await api.post<Deploy>(`${appsBase(projectId)}/${appId}/deploys/${deployId}/abort`)).data;

// Sends traffic back to the deploy kept warm in the other slot (EXC-918); it answers the deploy that serves again.
// With allowRestart a version whose copies are gone is redeployed instead, and the answer is that new deploy.
export const switchBackApp = async (
  projectId: string,
  appId: string,
  deployId: string,
  version: number,
  allowRestart = false,
): Promise<Deploy> =>
  (
    await api.post<Deploy>(
      `${appsBase(projectId)}/${appId}/switch-back`,
      allowRestart ? { deployId, allowRestart } : { deployId },
      { headers: { 'If-Match': String(version) } },
    )
  ).data;

// A pause, resume or deletion may wait minutes for the app's lease and pods
// (EXC-523), so the server answers once it has started it; acceptedAt tells a
// failure the app records afterwards from an older one.
export interface AppLifecycleAccepted {
  id: string;
  status: string;
  acceptedAt: string;
}

const RESPOND_ASYNC = { headers: { Prefer: 'respond-async' } };

export const pauseApp = async (projectId: string, appId: string): Promise<AppLifecycleAccepted> =>
  (
    await api.post<AppLifecycleAccepted>(
      `${appsBase(projectId)}/${appId}/pause`,
      undefined,
      RESPOND_ASYNC,
    )
  ).data;

// Stops nothing: an app that is paused stays so, any other is refused and left as it is.
export const keepAppPaused = async (projectId: string, appId: string): Promise<void> => {
  await api.post(`${appsBase(projectId)}/${appId}/pause?onlyIfPaused=true`);
};

export const resumeApp = async (projectId: string, appId: string): Promise<AppLifecycleAccepted> =>
  (
    await api.post<AppLifecycleAccepted>(
      `${appsBase(projectId)}/${appId}/resume`,
      undefined,
      RESPOND_ASYNC,
    )
  ).data;

// A container with a disk is only deleted with the explicit confirmation that erases it.
export const deleteApp = async (
  projectId: string,
  appId: string,
  confirmDeleteDisk = false,
): Promise<AppLifecycleAccepted> => {
  const url = `${appsBase(projectId)}/${appId}`;
  const response = confirmDeleteDisk
    ? await api.delete<AppLifecycleAccepted>(url, {
        data: { confirmDeleteDisk: true },
        ...RESPOND_ASYNC,
      })
    : await api.delete<AppLifecycleAccepted>(url, RESPOND_ASYNC);
  return response.data;
};

// The app, or null once it is gone.
const findApp = async (projectId: string, appId: string): Promise<App | null> => {
  try {
    return await getApp(projectId, appId);
  } catch (err) {
    if ((err as { response?: { status?: number } } | null)?.response?.status === 404) return null;
    throw err;
  }
};

export interface PendingLifecycle {
  operation: LifecycleOperation;
  acceptedAt: string;
}

export type LifecycleOutcome =
  { state: 'pending' } | { state: 'done' } | { state: 'failed'; reason: string };

const LIFECYCLE_DONE: Record<LifecycleOperation, (app: App | null) => boolean> = {
  pause: (app) => app?.status === 'PAUSED',
  resume: (app) => app?.status === 'ACTIVE',
  deletion: (app) => app === null,
};

// Whether the operation started at acceptedAt has finished, from the app as read.
export function lifecycleOutcome(pending: PendingLifecycle, app: App | null): LifecycleOutcome {
  const failure = app?.lifecycleFailure;
  if (
    failure?.operation === pending.operation &&
    parseInstant(failure.at) >= parseInstant(pending.acceptedAt)
  ) {
    return { state: 'failed', reason: failure.reason };
  }
  return LIFECYCLE_DONE[pending.operation](app) ? { state: 'done' } : { state: 'pending' };
}

export const getAppDisk = async (projectId: string, appId: string): Promise<AppDiskStatus> =>
  (await api.get<AppDiskStatus>(`${appsBase(projectId)}/${appId}/disk`)).data;

// Grows, or lowers a stopped app's disk; the server holds it to the plan cap.
export const resizeAppDisk = async (
  projectId: string,
  appId: string,
  size: string,
): Promise<{ id: string; disk: AppDisk }> =>
  (await api.post<{ id: string; disk: AppDisk }>(`${appsBase(projectId)}/${appId}/disk`, { size }))
    .data;

const NO_APPS: App[] = [];

// Every reader of the shared list goes through this one, or its answer would undo the mark of the others.
export const readApps = async (qc: QueryClient, projectId: string): Promise<App[]> => {
  const listed = await listApps(projectId);
  return withDeletions(qc, projectId, qc.getQueryData<App[]>(appsKey(projectId)), listed);
};

// Read by the card of an app while its pause, resume or deletion runs.
const lifecycleKey = (projectId: string, appId: string) => [...appKey(projectId, appId), 'lifecycle'] as const;

// A project's apps. Where the install does not host apps its route answers 404; that is no apps, never a failure.
// Every observer of the project's list goes through this gate: observers share one cache entry, so one that asked
// anyway would leave its 404 as the error of all of them (a delete dialog, the services page).
export const useApps = (projectId: string, enabled = true) => {
  const qc = useQueryClient();
  const hosting = useAppHostingEnabled();
  const query = useQuery({
    queryKey: appsKey(projectId),
    queryFn: () => readApps(qc, projectId),
    enabled: enabled && hosting.enabled && !!projectId,
    refetchInterval: (q) => deletionPoll(qc, q.state.data, (id) => lifecycleKey(projectId, id)),
  });
  if (hosting.isLoading || hosting.enabled) return query;
  return { ...query, data: NO_APPS, error: null, isError: false, isLoading: false, isPending: false, isSuccess: true } as typeof query;
};

// The apps filed under several ids, as one list that is known only when every one of them is.
export const useAppsOf = (projectIds: readonly string[], enabled = true) => {
  const qc = useQueryClient();
  const hosting = useAppHostingEnabled();
  const lists = useQueries({
    queries: projectIds.map((id) => ({ queryKey: appsKey(id), queryFn: () => readApps(qc, id), enabled: enabled && hosting.enabled })),
  });
  const off = !hosting.isLoading && !hosting.enabled;
  // A person may have no right to one of them: that is an answer, not a failure to try again.
  const refused = lists.map((list) => list.isError && [403, 404].includes(serverErrorStatus(list.error) ?? 0));
  return {
    data: off ? NO_APPS : lists.every((list, at) => list.data ?? refused[at]) ? lists.flatMap((list) => list.data ?? []) : undefined,
    isError: !off && lists.some((list, at) => list.isError && !refused[at]),
    refused: off ? [] : projectIds.filter((_, at) => refused[at]),
    refetch: () => { for (const list of lists) if (list.isError) void list.refetch(); },
  };
};

export const useApp = (projectId: string, appId: string) =>
  useQuery({
    queryKey: appKey(projectId, appId),
    queryFn: () => getApp(projectId, appId),
    enabled: !!projectId && !!appId,
  });

// Polls only while a deploy is still moving, so an idle page makes
// no requests.
export const useDeploys = (projectId: string, appId: string, pollMs: number, limit?: number) =>
  useQuery({
    queryKey: [...deploysKey(projectId, appId), limit ?? 'all'],
    queryFn: () => listDeploys(projectId, appId, limit),
    enabled: !!projectId && !!appId,
    refetchInterval: (query) => {
      // A canary still moves: it is promoted, aborted or ended by itself. The one that moves need not be the newest.
      const moving = query.state.data?.some((deploy) => isDeployInProgress(deploy.status) || deploy.status === 'canary');
      return moving ? pollMs : false;
    },
  });

// The app is written first so its secrets have an app to belong to.
export const useCreateApp = (projectId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ input, secrets }: AppSubmission) =>
      storeSecrets(projectId, await createApp(projectId, input), secrets),
    onSettled: () => qc.invalidateQueries({ queryKey: appsKey(projectId) }),
  });
};

export const useUpdateApp = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ version, input, secrets }: AppSubmission & { version: number }) =>
      storeSecrets(projectId, await updateApp(projectId, appId, version, input), secrets),
    onSettled: () => qc.invalidateQueries({ queryKey: appsKey(projectId) }),
  });
};

// A deploy by image moves the app's image and version, so the app is read
// again whenever the deploy given changes or finishes.
export const useAppFollowsDeploys = (projectId: string, appId: string, deploy?: Deploy) => {
  const qc = useQueryClient();
  const marker = deploy ? `${deploy.id}:${deploy.status}` : '';
  useEffect(() => {
    if (marker) qc.invalidateQueries({ queryKey: appKey(projectId, appId), exact: true });
  }, [qc, projectId, appId, marker]);
};

export const useSetAutoDeploy = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ version, autoDeploy }: { version: number; autoDeploy: boolean }) =>
      setAutoDeploy(projectId, appId, version, autoDeploy),
    onSuccess: (app) => qc.setQueryData(appKey(projectId, appId), app),
    onSettled: () => qc.invalidateQueries({ queryKey: appsKey(projectId) }),
  });
};

export const useSetDeployPolicy = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ version, policy }: { version: number; policy: DeployPolicy }) =>
      setDeployPolicy(projectId, appId, version, policy),
    onSuccess: (app) => qc.setQueryData(appKey(projectId, appId), app),
    onSettled: () => qc.invalidateQueries({ queryKey: appsKey(projectId) }),
  });
};

export const useDeployApp = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: () => deployApp(projectId, appId),
    onSuccess: () => qc.invalidateQueries({ queryKey: deploysKey(projectId, appId) }),
  });
};

export const useRedeployApp = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (deployId: string) => redeployApp(projectId, appId, deployId),
    onSuccess: () => qc.invalidateQueries({ queryKey: deploysKey(projectId, appId) }),
  });
};

export const useSwitchBackApp = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useMutation({
    // The version is read now, so the switch is made from what the app is, not from a page left open.
    mutationFn: async (target: string | { deployId: string; allowRestart: boolean }) => {
      const { deployId, allowRestart } =
        typeof target === 'string' ? { deployId: target, allowRestart: false } : target;
      return switchBackApp(
        projectId,
        appId,
        deployId,
        (await getApp(projectId, appId)).version,
        allowRestart,
      );
    },
    // The app record follows the version that serves, so the app is read again with the history.
    onSettled: () => qc.invalidateQueries({ queryKey: appKey(projectId, appId) }),
    onSuccess: () => qc.invalidateQueries({ queryKey: deploysKey(projectId, appId) }),
  });
};

// A promote or an abort of a canary; both move what serves, so the app and its history are read again.
export const useEndCanary = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useMutation({
    // A promote is made at the app version the user saw, so a change made since is refused (412).
    mutationFn: (
      end:
        | { deployId: string; action: 'abort' }
        | { deployId: string; action: 'promote'; version: number },
    ) =>
      end.action === 'promote'
        ? promoteCanary(projectId, appId, end.deployId, end.version)
        : abortCanary(projectId, appId, end.deployId),
    onSettled: () => {
      qc.invalidateQueries({ queryKey: appKey(projectId, appId) });
      qc.invalidateQueries({ queryKey: deploysKey(projectId, appId) });
    },
  });
};

const useLifecycle = (
  projectId: string,
  appId: string,
  operation: LifecycleOperation,
  action: (projectId: string, appId: string) => Promise<AppLifecycleAccepted>,
) =>
  useMutation({
    mutationFn: async (): Promise<PendingLifecycle> => ({
      operation,
      acceptedAt: (await action(projectId, appId)).acceptedAt,
    }),
  });

export const usePauseApp = (projectId: string, appId: string) =>
  useLifecycle(projectId, appId, 'pause', pauseApp);

export const useResumeApp = (projectId: string, appId: string) =>
  useLifecycle(projectId, appId, 'resume', resumeApp);

export const useDeleteApp = (projectId: string, appId: string, confirmDeleteDisk: boolean) => {
  const qc = useQueryClient();
  return useLifecycle(projectId, appId, 'deletion', async (project, app) => {
    const accepted = await deleteApp(project, app, confirmDeleteDisk);
    noteDeletion(qc, appsKey(project), project, app, accepted.acceptedAt);
    return accepted;
  });
};

export const useForgetApp = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useCallback(() => forgetApp(qc, appsKey(projectId), appId), [qc, projectId, appId]);
};

// Re-reads the project's containers, their deploys and disks.
export const useRefreshApps = (projectId: string) => {
  const qc = useQueryClient();
  return useCallback(() => qc.invalidateQueries({ queryKey: appsKey(projectId) }), [qc, projectId]);
};

// Reads the app until the operation it started finishes or records why it did
// not, keeping the page's copy of the app current meanwhile.
export const useFollowLifecycle = (
  projectId: string,
  appId: string,
  pending: PendingLifecycle | null,
  pollMs: number,
) => {
  const qc = useQueryClient();
  return useQuery({
    queryKey: [...lifecycleKey(projectId, appId), pending?.acceptedAt],
    queryFn: async (): Promise<LifecycleOutcome> => {
      const app = await findApp(projectId, appId);
      if (app) qc.setQueryData(appKey(projectId, appId), app);
      return pending ? lifecycleOutcome(pending, app) : { state: 'done' };
    },
    enabled: pending !== null,
    refetchInterval: (query) => (query.state.data?.state === 'pending' ? pollMs : false),
    gcTime: 0,
  });
};

// Each read runs a probe on the cluster, so it is fetched once and on Refresh.
export const useAppDisk = (projectId: string, appId: string) =>
  useQuery({
    queryKey: diskKey(projectId, appId),
    queryFn: () => getAppDisk(projectId, appId),
    enabled: !!projectId && !!appId,
    staleTime: 60_000,
    refetchOnWindowFocus: false,
  });

export const useResizeAppDisk = (projectId: string, appId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (size: string) => resizeAppDisk(projectId, appId, size),
    onSettled: () => qc.invalidateQueries({ queryKey: appsKey(projectId) }),
  });
};
