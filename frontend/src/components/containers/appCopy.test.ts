import { describe, test, expect } from 'vitest';
import {
  ROLLBACK_WINDOW,
  appDisplayStatus,
  canRollBack,
  describeTier,
  diskStopReason,
  isAppRunning,
  onPlatformRegistry,
  plainFailureReason,
  readOnlyFilesystemHint,
  restartSummary,
  suggestAppName,
} from './appCopy';
import type { App, Deploy } from '../../api/apps';

describe('plainFailureReason', () => {
  test.each([
    ['app rollout: web ImagePullBackOff: Back-off pulling image', /image could not be pulled/i],
    ['app rollout: web ErrImagePull: not found', /image could not be pulled/i],
    ['app rollout: web InvalidImageName: bad', /image name is not valid/i],
    ['app rollout: web CrashLoopBackOff: back-off restarting', /keeps crashing/i],
    ['app rollout: web CreateContainerConfigError: secret "x" not found', /could not be set up/i],
    ['app rollout: web did not become ready within 5m0s', /did not become ready in time/i],
    ['app rollout: web Unschedulable: no node can run runtime class "gvisor"', /no room to run/i],
    ['the project has no namespace to deploy into', /not ready to run containers/i],
    ['there is no room to run the app right now; try again later', /no room to run/i],
    [
      'read the pull credential for ghcr.io: the credential store could not be read',
      /credential for the image's registry could not be read/i,
    ],
    [
      'render app workload: resolve secret for "API_KEY": not found',
      /secret variable could not be read/i,
    ],
    [
      'render app workload: resolve "DATABASE_URL" (database appdb.DATABASE_URL): gone',
      /database variable could not be resolved/i,
    ],
    [
      'render app workload: resolve secret for "API_KEY": no value is stored',
      /has no value stored/i,
    ],
    [
      "the app's disk holds more than the plan allows: it holds 1200Mi and the plan allows 1Gi; the app was stopped",
      /disk holds more than the plan allows, so it was stopped\. What is on the disk is kept\. Write to support\./,
    ],
    [
      'the disk is larger than the plan allows: it is 2Gi and the plan allows 1Gi. What is on the disk is kept. Write to support',
      /disk is larger than the plan allows, so this version was not deployed\. What is on the disk is kept\. Write to support\./,
    ],
    [
      'render app workload: "API_KEY" is a secret and no resolver was given',
      /database and secret variables cannot be supplied/i,
    ],
    [
      'the pre-deploy command failed (exit code 3): ERROR: boom',
      /pre-deploy command failed.*nothing was switched/i,
    ],
    ['the pre-deploy command timed out after 5m0s', /pre-deploy command did not finish in time.*nothing was switched/i],
    ['the pre-deploy command could not run: ErrImagePull: denied', /pre-deploy command could not be started/i],
    ['the pre-deploy command was interrupted when the platform restarted; deploy again', /interrupted.*deploy again/i],
  ])('%s', (raw, expected) => {
    expect(plainFailureReason(raw)).toMatch(expected);
  });

  test.each([
    'Your app did not start: the image registry did not answer. Try the deploy again in a few minutes.',
    'Your app did not start: it ran out of memory. Raise its memory or reduce what it loads.',
    'Your app did not become ready in time. Check its logs, or try again.',
  ])('shows the sentence the server wrote for people: %s', (sentence) => {
    expect(plainFailureReason(sentence)).toBe(sentence);
  });

  test('falls back to a generic sentence rather than inventing a cause', () => {
    expect(plainFailureReason('something odd')).toBe('The deploy failed.');
    expect(plainFailureReason(undefined)).toBe('The deploy failed.');
  });
});

describe('describeTier', () => {
  test('describes each size in plain words with its replica cap', () => {
    expect(describeTier('FREE')).toMatchObject({ label: 'Small', maxReplicas: 1 });
    expect(describeTier('STANDARD')).toMatchObject({ label: 'Medium', maxReplicas: 3 });
    expect(describeTier('ENTERPRISE')).toMatchObject({ label: 'Large', maxReplicas: 3 });
  });
});

describe('appDisplayStatus', () => {
  const app = { replicas: 1 } as App;
  const withStatus = (status: Deploy['status']) => ({ status }) as Deploy;

  test.each([
    [app, undefined, 'Not deployed'],
    [{ replicas: 0 } as App, withStatus('succeeded'), 'Stopped'],
    [app, withStatus('pending'), 'Deploying'],
    [app, withStatus('rolling'), 'Deploying'],
    [app, withStatus('succeeded'), 'Running'],
    [app, withStatus('failed'), 'Failed'],
    // EXC-1305: a canary has its own word, and an aborted one leaves the version before it serving.
    [app, withStatus('canary'), 'Canary'],
    [app, withStatus('aborted'), 'Running'],
    [{ replicas: 1, status: 'PAUSED' } as App, withStatus('succeeded'), 'Paused'],
    [{ replicas: 1, status: 'PAUSING' } as App, withStatus('succeeded'), 'Pausing'],
    [{ replicas: 1, status: 'RESUMING' } as App, withStatus('succeeded'), 'Resuming'],
    [{ replicas: 1, status: 'DELETING' } as App, withStatus('succeeded'), 'Deleting'],
  ])('%#', (a, d, label) => {
    expect(appDisplayStatus(a, d).label).toBe(label);
  });

  test('only a queued or rolling deploy spins; an unknown one reads Unknown', () => {
    expect(appDisplayStatus(app, withStatus('pending')).tone).toBe('progress');
    expect(appDisplayStatus(app, withStatus('rolling')).tone).toBe('progress');
    expect(appDisplayStatus(app, withStatus('superseded'))).toEqual({ label: 'Replaced by a newer deploy', tone: 'neutral' });
    expect(appDisplayStatus(app, withStatus('exploded' as Deploy['status']))).toEqual({ label: 'Unknown (exploded)', tone: 'neutral' });
  });
});

describe('diskStopReason', () => {
  const reason =
    "the app's disk holds more than the plan allows: it holds 1200Mi and the plan allows 1Gi; the app was stopped";
  const paused = { status: 'PAUSED' } as App;
  const failed = (failureReason?: string) => ({ status: 'failed', failureReason }) as Deploy;

  test('names why a stopped app was stopped for its disk', () => {
    expect(diskStopReason(paused, failed(reason))).toBe(reason);
  });

  test.each([
    [{ status: 'ACTIVE' } as App, failed(reason)],
    [paused, failed('app rollout: web CrashLoopBackOff')],
    [paused, { status: 'succeeded', failureReason: reason } as Deploy],
    [paused, undefined],
  ])('is absent otherwise %#', (a, d) => {
    expect(diskStopReason(a, d)).toBeUndefined();
  });
});

describe('isAppRunning', () => {
  test.each([
    ['ACTIVE', true],
    ['PAUSING', true],
    ['RESUMING', true],
    ['DELETING', true],
    ['PAUSED', false],
    ['FAILED', false],
    ['PROVISIONING', false],
  ])('%s is running: %s', (status, running) => {
    expect(isAppRunning({ status } as App)).toBe(running);
  });
});

describe('suggestAppName', () => {
  test.each([
    ['nginx:1.27', 'nginx'],
    ['ghcr.io/acme/My_Web:1.0', 'my-web'],
    ['localhost:5000/api@sha256:abc', 'api'],
    ['', ''],
    ['x:1', ''],
    ['acme/9lives:1', ''],
    ['acme/proj-tool:1', ''],
  ])('%s → %s', (image, name) => {
    expect(suggestAppName(image)).toBe(name);
  });
});

describe('restartSummary (EXC-651)', () => {
  test('an app that ran out of memory says so', () => {
    const summary = restartSummary({
      restarts: { count: 3, lastReason: 'OOMKilled', lastExitCode: 137, lastAt: '2026-10-19T12:00:00Z' },
    });
    expect(summary?.short).toBe('3 restarts · out of memory');
    expect(summary?.detail).toMatch(/restarted 3 times/i);
    expect(summary?.detail).toMatch(/ran out of its memory/i);
  });

  test('an app that exited on its own points at its logs', () => {
    const summary = restartSummary({ restarts: { count: 1, lastReason: 'Error', lastExitCode: 1 } });
    expect(summary?.short).toBe('1 restart · exited (1)');
    expect(summary?.detail).toMatch(/logs/i);
  });

  test('an app that never restarted, or whose restarts are unknown, says nothing', () => {
    expect(restartSummary({ restarts: { count: 0 } })).toBeUndefined();
    expect(restartSummary({})).toBeUndefined();
  });
});

describe('plainFailureReason for a rejected health check (EXC-651)', () => {
  test('names the path and the answer', () => {
    const reason = plainFailureReason(
      'app rollout: web HealthCheckRejected: the health check GET /nope on port 8080 answered HTTP 404 on every check for 2m5s (13 checks); the app is running but does not serve that path: fix healthCheckPath or serve it',
    );
    expect(reason).toMatch(/\/nope/);
    expect(reason).toMatch(/404/);
    expect(reason).toMatch(/health check path/i);
  });
});

describe('rollback window', () => {
  const built = `registry.excalibase.internal/proj-1/web@sha256:${'a'.repeat(64)}`;
  const row = (overrides: Partial<Deploy>): Deploy => ({
    id: 'dep-1',
    appId: 'app-1',
    projectId: 'proj-1',
    revision: 1,
    image: 'nginx:1.27',
    status: 'superseded',
    createdBy: 'dev@example.com',
    createdAt: '2026-10-01T10:00:00Z',
    ...overrides,
  });

  test('only platform-registry deploys are windowed', () => {
    const gitBuild = row({ source: 'git-build', image: built });
    const rollbackOfIt = row({ id: 'dep-2', source: 'studio', image: built, redeployOf: 'dep-1' });
    const image = row({ id: 'dep-3', source: 'api', image: 'ghcr.io/acme/web:1' });
    const windowed = onPlatformRegistry([image, rollbackOfIt, gitBuild]);
    expect([windowed(gitBuild), windowed(rollbackOfIt), windowed(image)]).toEqual([
      true,
      true,
      false,
    ]);
    expect(onPlatformRegistry([image])(image)).toBe(false);
  });

  test('canRollBack applies the window only to windowed deploys, and never to the running one', () => {
    expect(canRollBack(ROLLBACK_WINDOW + 2, false, false)).toBe(true);
    expect(canRollBack(ROLLBACK_WINDOW + 2, false, true)).toBe(false);
    expect(canRollBack(ROLLBACK_WINDOW + 2, true, true)).toBe(true);
    expect(canRollBack(ROLLBACK_WINDOW - 1, false, true)).toBe(true);
  });
});

describe('readOnlyFilesystemHint', () => {
  test('names the writable paths when the text mentions the read-only root', () => {
    const hint = readOnlyFilesystemHint('mkdir() "/var/cache/nginx/client_temp" failed (30: Read-only file system)');
    expect(hint).toMatch(/\/tmp/);
    expect(hint).toMatch(/\/var\/cache/);
    expect(hint).toMatch(/\/var\/run/);
  });

  test('is silent for anything else', () => {
    expect(readOnlyFilesystemHint('listening on 8080')).toBeUndefined();
    expect(readOnlyFilesystemHint(undefined)).toBeUndefined();
  });

  test('a failed deploy whose reason says so gets the hint too', () => {
    expect(plainFailureReason('app rollout: Error: Read-only file system')).toMatch(/\/var\/cache/);
  });
});
