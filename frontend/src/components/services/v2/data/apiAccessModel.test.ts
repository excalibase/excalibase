import { describe, expect, it } from 'vitest';
import type { PermissionDocument } from '../../../../api/permissions';
import { cellOn, filterSummary, pendingChanges, ruleKey } from './apiAccessModel';

const doc: PermissionDocument = {
  projectId: 'p1', version: 3, functions: [], functionPermissions: [],
  tables: [
    { table: 'public.orders', role: 'user', select: { filter: { customer_id: { _eq: 'X-Excalibase-User-Id' } }, columns: '*' }, insert: { check: {}, columns: '*' } },
    { table: 'public.customers', role: 'user', select: { filter: {}, columns: '*' } },
  ],
};

describe('cellOn', () => {
  it('is on where the document has the permission, off where it has not', () => {
    expect(cellOn(doc, {}, 'public.orders', 'user', 'select')).toBe(true);
    expect(cellOn(doc, {}, 'public.orders', 'user', 'delete')).toBe(false);
    expect(cellOn(doc, {}, 'public.orders', 'anon', 'select')).toBe(false);
  });
  it('follows a ticked box over the document', () => {
    expect(cellOn(doc, { [ruleKey('public.orders', 'user', 'delete')]: true }, 'public.orders', 'user', 'delete')).toBe(true);
    expect(cellOn(doc, { [ruleKey('public.orders', 'user', 'select')]: false }, 'public.orders', 'user', 'select')).toBe(false);
  });
});

describe('pendingChanges', () => {
  it('adds full access for a newly ticked box and removes an unticked one', () => {
    const draft = { [ruleKey('public.orders', 'anon', 'select')]: true, [ruleKey('public.orders', 'user', 'insert')]: false };
    expect(pendingChanges(doc, draft)).toEqual([
      { table: 'public.orders', role: 'anon', operation: 'select', action: 'put' },
      { table: 'public.orders', role: 'user', operation: 'insert', action: 'delete' },
    ]);
  });
  it('skips a box that already says what the document says, so a custom rule is not replaced', () => {
    const draft = { [ruleKey('public.orders', 'user', 'select')]: true, [ruleKey('public.orders', 'user', 'delete')]: false };
    expect(pendingChanges(doc, draft)).toEqual([]);
  });
});

describe('another schema', () => {
  const mysql: PermissionDocument = { ...doc, tables: [{ table: 'app.orders', role: 'user', select: { filter: {}, columns: '*' } }] };
  it('reads and saves under the schema the table has, not public', () => {
    expect(cellOn(mysql, {}, 'app.orders', 'user', 'select')).toBe(true);
    expect(cellOn(mysql, {}, 'public.orders', 'user', 'select')).toBe(false);
    expect(pendingChanges(mysql, { [ruleKey('app.orders', 'anon', 'select')]: true })).toEqual([{ table: 'app.orders', role: 'anon', operation: 'select', action: 'put' }]);
  });
});

describe('filterSummary', () => {
  it('says all rows with no filter', () => expect(filterSummary(doc, 'public.customers', 'user')).toBe('reads all rows, no filter'));
  it('shows the filter of a row rule', () => expect(filterSummary(doc, 'public.orders', 'user')).toBe('{"customer_id":{"_eq":"X-Excalibase-User-Id"}}'));
  it('says no rights where the role has no rule', () => expect(filterSummary(doc, 'public.orders', 'anon')).toBe('no rights'));
});
