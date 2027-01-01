import { describe, expect, test } from 'vitest';
import type { Deploy, DeployStatus } from '../../api/apps';
import { currentDeploy } from './currentDeploy';

const deploy = (revision: number, status: DeployStatus, finishedAt?: string) => ({ id: `d${revision}`, revision, status, finishedAt }) as Deploy;

describe('currentDeploy', () => {
  test.each([
    ['none', [], undefined],
    ['the newest', [deploy(3, 'succeeded', '2026-10-01T00:03:00Z'), deploy(2, 'failed', '2026-10-01T00:02:00Z')], 3],
    ['a failed newest', [deploy(3, 'failed', '2026-10-01T00:03:00Z'), deploy(2, 'succeeded', '2026-10-01T00:02:00Z')], 3],
    ['the one that runs behind refused ones', [deploy(4, 'failed', '2026-10-01T00:04:00Z'), deploy(3, 'failed', '2026-10-01T00:03:00Z'), deploy(2, 'rolling'), deploy(1, 'succeeded', '2026-10-01T00:01:00Z')], 2],
    ['the one that went live after a refused one', [deploy(3, 'failed', '2026-10-01T00:03:00Z'), deploy(2, 'succeeded', '2026-10-01T00:05:00Z')], 2],
    ['a canary', [deploy(3, 'canary'), deploy(2, 'succeeded', '2026-10-01T00:02:00Z')], 3],
  ])('%s', (_, deploys, want) => {
    expect(currentDeploy(deploys as Deploy[])?.revision).toBe(want);
  });
});
