import { describe, test, expect } from 'vitest';
import { parseGiB, orgUsage } from './usageModel';
import type { TierConfig } from '../../api/tiers';
import type { DatabaseInstance } from '../../types';
import type { ProjectContainer } from '../../api/projectContainers';

const tier = (extra: Partial<TierConfig> = {}) => ({ tier: 'FREE', maxProjects: 1, maxApps: 2, storageSize: '5Gi', maxStorageSize: '5Gi', cpu: '0.5', memory: '512Mi', ...extra }) as TierConfig;
const proj = (projectId: string, extra: object = {}) => ({ projectId, orgId: 'o', status: 'ACTIVE', ...extra }) as unknown as DatabaseInstance;
const database = (id: string, status = 'ACTIVE') => ({ kind: 'database', id, name: id, status });
const held = (id: string, services: object[] = [database(id)], extra: object = {}) =>
  ({ id, orgId: 'o', name: id, status: 'ACTIVE', createdAt: '', services, ...extra }) as unknown as ProjectContainer;

describe('parseGiB', () => {
  test('reads Gi, Ti, Mi and a bare number as bytes-free units, rejects junk', () => {
    expect(parseGiB('5Gi')).toBe(5);
    expect(parseGiB('2Ti')).toBe(2048);
    expect(parseGiB('512Mi')).toBe(0.5);
    expect(parseGiB('')).toBeNull();
    expect(parseGiB(undefined)).toBeNull();
    expect(parseGiB('lots')).toBeNull();
  });
});

describe('orgUsage', () => {
  test('counts projects against the plan, not the databases in them', () => {
    const usage = orgUsage([proj('a'), proj('b')], tier(), new Map(), { containers: [held('one', [database('a'), database('b')])] });
    expect(usage.projects).toEqual({ used: 1, limit: 1 });
    expect(usage.databases).toBe(2);
  });

  test('counts a project as the server does', () => {
    const containers = [
      held('empty', [{ ...database('e', ''), noDatabase: true }]),
      held('deleting', [database('d')], { status: 'DELETING' }),
      held('failed', [database('f', 'FAILED')]),
      held('failed-with-app', [database('g', 'FAILED'), { kind: 'app', id: 'x', name: 'x', status: 'RUNNING' }]),
      held('copy-only', [database('r')]),
    ];
    const usage = orgUsage([proj('r', { kind: 'READ_REPLICA' })], tier({ maxProjects: 5 }), new Map(), { containers });
    expect(usage.projects.used).toBe(2);
  });

  test('says no count while the project list is unread', () => {
    expect(orgUsage([proj('a')], tier(), new Map()).projects.used).toBeNull();
  });

  test('the limit the server enforces wins over the number saved on the plan', () => {
    expect(orgUsage([], tier({ maxProjects: 2, maxProjectsInForce: 1 }), new Map()).projects.limit).toBe(1);
    expect(orgUsage([], tier({ maxProjects: 2, maxProjectsInForce: 0 }), new Map()).projects.limit).toBeNull();
  });

  test('a limit of 0 means unlimited', () => {
    expect(orgUsage([proj('a')], tier({ maxProjects: 0 }), new Map()).projects.limit).toBeNull();
  });

  test('storage is summed from the sizes the projects report, and absent when none report one', () => {
    const withSize = orgUsage([proj('a', { storageSize: '5Gi' }), proj('b', { storageSize: '10Gi' })], tier(), new Map());
    expect(withSize.storageGiB).toBe(15);
    expect(orgUsage([proj('a')], tier(), new Map()).storageGiB).toBeNull();
  });

  test('apps per project come from the loaded lists; an unloaded list stays unknown', () => {
    const usage = orgUsage([proj('a'), proj('b')], tier(), new Map([['a', { apps: [{}, {}] as never }]]));
    expect(usage.perProject).toEqual([
      { projectId: 'a', name: 'a', apps: 2, storageGiB: null },
      { projectId: 'b', name: 'b', apps: null, storageGiB: null },
    ]);
  });

  test('no tier list yet gives no limits, never zero', () => {
    const usage = orgUsage([proj('a')], undefined, new Map());
    expect(usage.projects).toEqual({ used: null, limit: null });
    expect(usage.limitsKnown).toBe(false);
  });

  test('self-hosted installs show no limit even though the plan list has one', () => {
    const usage = orgUsage([proj('a')], tier({ maxProjects: 1 }), new Map(), { selfHosted: true });
    expect(usage.projects).toEqual({ used: null, limit: null });
    expect(usage.limitsKnown).toBe(true);
  });

  test('self-hosted with no plan list still reads as no limit', () => {
    const usage = orgUsage([proj('a')], undefined, new Map(), { selfHosted: true });
    expect(usage.projects).toEqual({ used: null, limit: null });
    expect(usage.limitsKnown).toBe(true);
  });

  test('self-hosted is only believed once the config has answered', () => {
    const usage = orgUsage([proj('a')], undefined, new Map(), { selfHosted: true, ready: false });
    expect(usage.limitsKnown).toBe(false);
  });

  test('a cloud install without its plan list does not know its limits', () => {
    const usage = orgUsage([proj('a')], undefined, new Map(), { selfHosted: false });
    expect(usage.limitsKnown).toBe(false);
  });

  test('before the config answers no plan is read and no limit is known', () => {
    const usage = orgUsage([proj('a')], tier({ maxProjects: 1 }), new Map(), { ready: false });
    expect(usage.projects.limit).toBeNull();
    expect(usage.limitsKnown).toBe(false);
  });

  test('a project without a database reports no disk, whatever size the row still holds', () => {
    const usage = orgUsage([proj('a', { noDatabase: true, storageSize: '5Gi' })], tier(), new Map());
    expect(usage.perProject[0].storageGiB).toBeNull();
    expect(usage.storageGiB).toBeNull();
  });

  test('the disk total is partial when a project with a database reports no size', () => {
    const usage = orgUsage([proj('a', { storageSize: '5Gi' }), proj('b')], tier(), new Map());
    expect(usage.storageGiB).toBe(5);
    expect(usage.storagePartial).toBe(true);
    expect(orgUsage([proj('a', { storageSize: '5Gi' }), proj('b', { noDatabase: true })], tier(), new Map()).storagePartial).toBe(false);
  });

  test('apps stay unknown when app hosting is off, not 0', () => {
    const usage = orgUsage([proj('a')], tier(), new Map([['a', { apps: [] }]]), { appsOn: false });
    expect(usage.perProject[0].apps).toBeNull();
  });
});

// Mirrors HoldsOrgProjectSlot / NonSlotStatuses in server-go/internal/storage/org_limit.go.
describe('which statuses hold a project slot', () => {
  test.each([
    ['ACTIVE', 'ACTIVE', 1], ['ACTIVE', 'FAILED', 0], ['ACTIVE', 'PAUSED', 1], ['ACTIVE', 'PROVISIONING', 1],
    ['PENDING_DELETION', 'ACTIVE', 0], ['DELETING', 'ACTIVE', 0], ['BACKUPS_PENDING_DELETE', 'ACTIVE', 0], ['DELETED', 'ACTIVE', 0],
  ])('a %s project with a %s database holds %i slot', (projectStatus, databaseStatus, expected) => {
    const containers = [held('a', [database('a', databaseStatus)], { status: projectStatus })];
    expect(orgUsage([], tier(), new Map(), { containers }).projects.used).toBe(expected);
  });
});
