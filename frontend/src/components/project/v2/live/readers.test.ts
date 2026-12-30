import { describe, expect, test } from 'vitest';
import type { PermissionDocument, TablePermissions } from '../../../../api/permissions';
import { readersOf } from './readers';

const rule = (role: string, select: Partial<NonNullable<TablePermissions['select']>> = {}): TablePermissions =>
  ({ table: 'app.orders', role, select: { filter: {}, columns: '*', ...select } });
const doc = (...tables: TablePermissions[]): PermissionDocument =>
  ({ projectId: 'p1', version: 1, tables, functions: [], functionPermissions: [] });
const of = (...tables: TablePermissions[]) => readersOf(doc(...tables), 'app.orders');

describe('who reads, from the stored rules', () => {
  test('no rule is nobody, one rule for users is users', () => {
    expect(of()).toBe('nobody');
    expect(of(rule('user'))).toBe('users');
  });

  test('public in whichever order the two rules come', () => {
    expect(of(rule('anon'), rule('user'))).toBe('public');
    expect(of(rule('user'), rule('anon'))).toBe('public');
  });

  test('a rule that names columns is not a ready-made one', () => {
    expect(of(rule('user', { columns: ['title'] }))).toBe('custom');
  });

  test('a rule with a limit is not a ready-made one', () => {
    expect(of(rule('user', { limit: 10 }))).toBe('custom');
  });

  test('a rule with a filter, or for another role, is custom', () => {
    expect(of(rule('user', { filter: { title: { _eq: 'a' } } }))).toBe('custom');
    expect(of(rule('editor'))).toBe('custom');
    expect(of(rule('anon'))).toBe('custom');
  });
});
