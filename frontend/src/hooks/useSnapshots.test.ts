import { describe, test, expect } from 'vitest';
import { snapshotExportUrl } from './useSnapshots';
import { API_BASE } from '../api/base';

describe('snapshotExportUrl', () => {
  test('is the bare export route without choices', () => {
    expect(snapshotExportUrl('p1')).toBe(`${API_BASE}/provision/p1/snapshot/export`);
  });

  test('carries every choice, repeating the table lists', () => {
    const url = snapshotExportUrl('p1', {
      format: 'plain', schemaOnly: true, dataOnly: true, tables: ['a', 'b'], excludeTables: ['c'],
    });
    expect(url).toBe(
      `${API_BASE}/provision/p1/snapshot/export?format=plain&schemaOnly=true&dataOnly=true&tables=a&tables=b&excludeTables=c`,
    );
  });
});
