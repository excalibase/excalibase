import { describe, expect, test } from 'vitest';
import type { SiteDeploy } from '../../../../api/sites';
import { siteDeployRows } from './siteDeployRows';

const deploy = (id: string, status: SiteDeploy['status'], extra: Partial<SiteDeploy> = {}): SiteDeploy => ({
  id, siteId: 'web', projectId: 'p1', status, fileCount: 3, totalBytes: 2 * 1048576, spaFallback: false, createdBy: 'u1', createdAt: '2026-10-01T00:00:00Z', live: false, ...extra,
});

describe('siteDeployRows', () => {
  test('the live deploy says Current version and offers no action', () => {
    const [row] = siteDeployRows([deploy('d2', 'SUCCEEDED', { live: true })]);
    expect(row).toMatchObject({ status: 'Live', note: 'Current version', tone: 'success', action: null });
  });

  test('a failed deploy says why and that the previous version stays live while one is live', () => {
    const rows = siteDeployRows([deploy('d3', 'FAILED', { failureReason: 'the upload was incomplete' }), deploy('d2', 'SUCCEEDED', { live: true })]);
    expect(rows[0].note).toBe('the upload was incomplete. The previous version stays live.');
    expect(rows[0].tone).toBe('error');
  });

  test('a failed deploy with nothing live does not claim a previous version', () => {
    const [row] = siteDeployRows([deploy('d1', 'FAILED', { failureReason: 'too many files' })]);
    expect(row.note).toBe('too many files');
  });

  test('a replaced deploy offers Roll back, found by its id', () => {
    const rows = siteDeployRows([deploy('d2', 'SUCCEEDED', { live: true }), deploy('d1', 'SUCCEEDED')]);
    expect(rows[1]).toMatchObject({ status: 'Replaced', action: { label: 'Roll back', id: 'd1' } });
  });

  test('a deploy still publishing has no action', () => {
    const [row] = siteDeployRows([deploy('d1', 'PENDING')]);
    expect(row).toMatchObject({ status: 'Publishing', action: null });
  });

  test('files shows the count and size; who names the deploy token CI used, else the person', () => {
    const rows = siteDeployRows([deploy('d2', 'SUCCEEDED', { deployTokenName: 'gha', live: true }), deploy('d1', 'SUCCEEDED', { createdByName: 'admin', fileCount: 1 })]);
    expect(rows[0].files).toBe('3 files · 2.0 MB');
    expect(rows[0].who).toBe('gha (CI)');
    expect(rows[1].files).toBe('1 file · 2.0 MB');
    expect(rows[1].who).toBe('admin');
  });

  test('who falls back to a neutral word when the account is gone', () => {
    const [row] = siteDeployRows([deploy('d1', 'SUCCEEDED', { createdByName: undefined })]);
    expect(row.who).toBe('A removed account');
  });

  test('a label the deploy came with is carried to the row', () => {
    const [row] = siteDeployRows([deploy('d1', 'SUCCEEDED', { label: 'main@4f1e9a2' })]);
    expect(row.label).toBe('main@4f1e9a2');
    expect(siteDeployRows([deploy('d2', 'SUCCEEDED')])[0].label).toBeUndefined();
  });
});
