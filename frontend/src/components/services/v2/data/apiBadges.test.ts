import { describe, expect, it } from 'vitest';
import type { PermissionDocument } from '../../../../api/permissions';
import { apiBadges } from './apiBadges';

const doc = (tables: PermissionDocument['tables']): PermissionDocument => ({ projectId: 'p1', version: 1, tables, functions: [], functionPermissions: [] });

describe('apiBadges', () => {
  it('shows nothing until the permission document is there', () => {
    expect(apiBadges(undefined, 'public', 'orders')).toEqual([]);
  });
  it('says user can read and anon has no access', () => {
    const badges = apiBadges(doc([{ table: 'public.orders', role: 'user', select: { filter: {}, columns: '*' } }]), 'public', 'orders');
    expect(badges.map((b) => [b.label, b.tone])).toEqual([['API: user can read', 'ok'], ['anon: no access', 'warn']]);
  });
  it('flags an anon read as the wide one', () => {
    const badges = apiBadges(doc([{ table: 'public.orders', role: 'anon', select: { filter: {}, columns: '*' } }]), 'public', 'orders');
    expect(badges.map((b) => [b.label, b.tone])).toEqual([['API: user no access', 'warn'], ['anon: can read', 'bad']]);
  });
  it('ignores another table', () => {
    const badges = apiBadges(doc([{ table: 'public.customers', role: 'user', select: { filter: {}, columns: '*' } }]), 'public', 'orders');
    expect(badges[0].label).toBe('API: user no access');
  });
});

describe('what the anon badge says on hover (EXC-1252)', () => {
  it('says anon is anyone, with or without a key', () => {
    const [, open] = apiBadges(doc([{ table: 'public.orders', role: 'anon', select: { filter: {}, columns: '*' } }]), 'public', 'orders');
    const [, shut] = apiBadges(doc([]), 'public', 'orders');
    expect(open.title).toBe('Anyone can read this table, with or without a key');
    expect(shut.title).toBe('Requests with no sign-in cannot read this table');
  });
});
