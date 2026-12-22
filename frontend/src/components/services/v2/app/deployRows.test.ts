import { describe, expect, test } from 'vitest';
import type { Deploy } from '../../../../api/apps';
import { deployRows } from './deployRows';

const deploy = (revision: number, status: Deploy['status'], extra: Partial<Deploy> = {}): Deploy => ({
  id: `d${revision}`, appId: 'api', projectId: 'p1', revision, image: `ghcr.io/me/api:${revision}`, status,
  createdBy: 'admin', createdAt: '2026-10-01T00:00:00Z', ...extra,
});

describe('deployRows', () => {
  test('the newest successful deploy is Live and offers Redeploy', () => {
    const [row] = deployRows([deploy(2, 'succeeded'), deploy(1, 'succeeded')]);
    expect(row).toMatchObject({ id: 'd2', status: 'Live', note: 'Current version', tone: 'success', action: { label: 'Redeploy', id: 'd2' } });
  });

  test('an older successful deploy is replaced and offers Roll back', () => {
    const rows = deployRows([deploy(2, 'succeeded'), deploy(1, 'succeeded')]);
    expect(rows[1]).toMatchObject({ status: 'Succeeded', note: 'Replaced by a newer deploy', action: { label: 'Roll back', id: 'd1' } });
  });

  test('a failed deploy says why and that the previous version stayed live', () => {
    const rows = deployRows([deploy(2, 'failed', { failureReason: 'ImagePullBackOff' }), deploy(1, 'succeeded')]);
    expect(rows[0]).toMatchObject({ status: 'Failed', tone: 'error', action: { label: 'Retry', id: 'd2' } });
    expect(rows[0].note).toMatch(/previous version stayed live/);
  });

  test('a failed deploy with nothing live before it does not claim a previous version', () => {
    const [row] = deployRows([deploy(1, 'failed')]);
    expect(row.note).not.toMatch(/stayed live/);
  });

  test('who names the CI source and the person otherwise', () => {
    const rows = deployRows([deploy(3, 'succeeded', { source: 'api', createdBy: 'ci-token' }), deploy(2, 'succeeded', { source: 'image-watcher' }), deploy(1, 'succeeded')], (id) => id);
    expect(rows.map((r) => r.who)).toEqual(['ci-token (CI)', 'Image watcher', 'admin']);
  });

  test('who is a name, never an account id', () => {
    const names = new Map([['4a387d4644aec2c9', 'mai']]);
    const rows = deployRows([
      deploy(3, 'succeeded', { createdBy: '4a387d4644aec2c9' }),
      deploy(2, 'succeeded', { createdBy: '4a387d4644aec2c9', source: 'api' }),
      deploy(1, 'succeeded', { createdBy: 'ffffffffffffffff' }),
    ], (id) => names.get(id));
    expect(rows.map((r) => r.who)).toEqual(['mai', 'mai (CI)', 'Another account']);
  });

  test('a redeploy is marked with the revision it ran again, before its other note', () => {
    const rows = deployRows([deploy(3, 'succeeded', { redeployOf: 'd2' }), deploy(2, 'succeeded', { redeployOf: 'gone' }), deploy(1, 'succeeded')]);
    expect(rows.map((r) => r.note)).toEqual([
      'Redeploy of revision 2 · Current version',
      'Redeploy of an earlier revision · Replaced by a newer deploy',
      'Replaced by a newer deploy',
    ]);
  });

  test('a redeploy still moving carries only the mark', () => {
    const [row] = deployRows([deploy(2, 'rolling', { redeployOf: 'd1' }), deploy(1, 'succeeded')]);
    expect(row.note).toBe('Redeploy of revision 1');
  });

  test('a deploy still moving has no action', () => {
    const [row] = deployRows([deploy(2, 'rolling'), deploy(1, 'succeeded')]);
    expect(row.action).toBeNull();
    expect(row.status).toBe('Rolling out');
  });

  test('a platform-registry deploy beyond the rollback window has no action', () => {
    const list = Array.from({ length: 13 }, (_, i) => deploy(13 - i, 'succeeded', { source: 'git-build' }));
    const rows = deployRows(list);
    expect(rows[2].action?.label).toBe('Roll back');
    expect(rows[12].action).toBeNull();
  });
});
