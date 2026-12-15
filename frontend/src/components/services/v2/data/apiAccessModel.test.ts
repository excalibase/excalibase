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
    expect(cellOn(doc, {}, 'orders', 'user', 'select')).toBe(true);
    expect(cellOn(doc, {}, 'orders', 'user', 'delete')).toBe(false);
    expect(cellOn(doc, {}, 'orders', 'anon', 'select')).toBe(false);
  });
  it('follows a ticked box over the document', () => {
    expect(cellOn(doc, { [ruleKey('orders', 'user', 'delete')]: true }, 'orders', 'user', 'delete')).toBe(true);
    expect(cellOn(doc, { [ruleKey('orders', 'user', 'select')]: false }, 'orders', 'user', 'select')).toBe(false);
  });
});

describe('pendingChanges', () => {
  it('adds full access for a newly ticked box and removes an unticked one', () => {
    const draft = { [ruleKey('orders', 'anon', 'select')]: true, [ruleKey('orders', 'user', 'insert')]: false };
    expect(pendingChanges(doc, draft)).toEqual([
      { table: 'public.orders', role: 'anon', operation: 'select', action: 'put' },
      { table: 'public.orders', role: 'user', operation: 'insert', action: 'delete' },
    ]);
  });
  it('skips a box that already says what the document says, so a custom rule is not replaced', () => {
    const draft = { [ruleKey('orders', 'user', 'select')]: true, [ruleKey('orders', 'user', 'delete')]: false };
    expect(pendingChanges(doc, draft)).toEqual([]);
  });
});

describe('filterSummary', () => {
  it('says all rows with no filter', () => expect(filterSummary(doc, 'customers', 'user')).toBe('all rows'));
  it('shows the filter of a row rule', () => expect(filterSummary(doc, 'orders', 'user')).toBe('{"customer_id":{"_eq":"X-Excalibase-User-Id"}}'));
  it('says all rows where the role has no rule', () => expect(filterSummary(doc, 'orders', 'anon')).toBe('all rows'));
});
