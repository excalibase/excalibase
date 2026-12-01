import { describe, test, expect } from 'vitest';
import { snapshotExportAction, snapshotExportFields } from './useSnapshots';
import { API_BASE } from '../api/base';

describe('snapshot export form', () => {
  test('posts to the export route', () => {
    expect(snapshotExportAction('p1')).toBe(`${API_BASE}/provision/p1/snapshot/export`);
  });

  test('has no fields without choices', () => {
    expect(snapshotExportFields()).toEqual([]);
  });

  test('carries every choice, repeating the table lists', () => {
    expect(snapshotExportFields({
      format: 'plain', schemaOnly: true, dataOnly: true, tables: ['a', 'b'], excludeTables: ['c'],
    })).toEqual([
      ['format', 'plain'], ['schemaOnly', 'true'], ['dataOnly', 'true'],
      ['tables', 'a'], ['tables', 'b'], ['excludeTables', 'c'],
    ]);
  });
});
