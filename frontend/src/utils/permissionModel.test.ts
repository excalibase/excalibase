import { describe, test, expect } from 'vitest';
import type { PermissionDocument } from '../api/permissions';
import { fullAccess, permissionFor, rolesWithSelect, tableKey } from './permissionModel';

const DOC: PermissionDocument = {
  projectId: 'p1',
  version: 1,
  tables: [
    { table: 'public.orders', role: 'user', select: { filter: {}, columns: '*' }, insert: { check: {}, columns: ['total'] } },
    { table: 'public.orders', role: 'editor', update: { filter: {}, columns: '*' } },
    { table: 'public.orders', role: 'anon', select: { filter: { a: { _eq: 1 } }, columns: '*' } },
    { table: 'public.customers', role: 'manager', select: { filter: {}, columns: '*' } },
  ],
  functions: [],
  functionPermissions: [],
};

describe('permission model', () => {
  test('tableKey qualifies a table', () => {
    expect(tableKey('public', 'orders')).toBe('public.orders');
    expect(tableKey('', 'orders')).toBe('public.orders');
  });

  test('permissionFor finds one operation', () => {
    expect(permissionFor(DOC, 'public.orders', 'user', 'insert')).toEqual({ check: {}, columns: ['total'] });
    expect(permissionFor(DOC, 'public.orders', 'user', 'delete')).toBeUndefined();
    expect(permissionFor(undefined, 'public.orders', 'user', 'select')).toBeUndefined();
  });

  test('rolesWithSelect lists who can read a table', () => {
    expect(rolesWithSelect(DOC, 'public.orders')).toEqual(['anon', 'user']);
    expect(rolesWithSelect(DOC, 'public.customers')).toEqual(['manager']);
    expect(rolesWithSelect(DOC, 'public.none')).toEqual([]);
  });

  test('fullAccess builds each operation with no checks and every column', () => {
    expect(fullAccess('select')).toEqual({ filter: {}, columns: '*' });
    expect(fullAccess('insert')).toEqual({ check: {}, columns: '*' });
    expect(fullAccess('update')).toEqual({ filter: {}, check: {}, columns: '*' });
    expect(fullAccess('delete')).toEqual({ filter: {} });
  });
});
