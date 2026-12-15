import { describe, expect, test } from 'vitest';
import { firstTable, onboardingSteps, rolesReading } from './onboardingModel';

const doc = (tables: Array<{ table: string; role: string; select?: object }>) => ({ projectId: 'p1', version: 1, tables, functions: [], functionPermissions: [] }) as never;
const base = { running: true, tables: [{ name: 'orders', schema: 'public' }], permissions: doc([]), keys: [], cors: { allowedOrigins: [], allowWildcard: false } };
const done = (input: Parameters<typeof onboardingSteps>[0]) => onboardingSteps(input).map((step) => step.done);

describe('onboardingSteps', () => {
  test('six steps in the canvas order', () => {
    expect(onboardingSteps(base).map((s) => s.key)).toEqual(['project', 'table', 'access', 'key', 'origin', 'call']);
  });
  test('a running project with a table is two of six', () => {
    expect(done(base)).toEqual([true, true, false, false, false, false]);
  });
  test('a project that is not running has not started', () => {
    expect(done({ ...base, running: false })[0]).toBe(false);
  });
  test('no table, or a table list that has not loaded, leaves the table step open', () => {
    expect(done({ ...base, tables: [] })[1]).toBe(false);
    expect(done({ ...base, tables: undefined })[1]).toBe(false);
  });
  test('access is done once a role can read the first table', () => {
    const read = doc([{ table: 'public.orders', role: 'anon', select: { columns: '*' } }]);
    expect(done({ ...base, permissions: read })[2]).toBe(true);
  });
  test('a read on another table does not count', () => {
    const other = doc([{ table: 'public.items', role: 'anon', select: { columns: '*' } }]);
    expect(done({ ...base, permissions: other })[2]).toBe(false);
  });
  test('a key is done only when publishable', () => {
    const secret = { id: 1, keyType: 'secret', keyPrefix: 'a', name: 'n', createdAt: '' };
    const pub = { ...secret, keyType: 'publishable' };
    expect(done({ ...base, keys: [secret] as never })[3]).toBe(false);
    expect(done({ ...base, keys: [pub] as never })[3]).toBe(true);
  });
  test('an origin or the wildcard is done', () => {
    expect(done({ ...base, cors: { allowedOrigins: ['http://localhost:5173'], allowWildcard: false } })[4]).toBe(true);
    expect(done({ ...base, cors: { allowedOrigins: [], allowWildcard: true } })[4]).toBe(true);
  });
  test('the first call is done when a publishable key has been used', () => {
    const used = { id: 1, keyType: 'publishable', keyPrefix: 'a', name: 'n', createdAt: '', lastUsedAt: '2026-12-16T00:00:00Z' };
    const unused = { ...used, lastUsedAt: undefined };
    expect(done({ ...base, keys: [unused] as never })[5]).toBe(false);
    expect(done({ ...base, keys: [used] as never })[5]).toBe(true);
  });
  test('a read that failed leaves its step open, never done', () => {
    expect(done({ ...base, permissions: undefined, keys: undefined, cors: undefined }).slice(2)).toEqual([false, false, false, false]);
  });
});

describe('helpers', () => {
  test('firstTable and rolesReading', () => {
    expect(firstTable([{ name: 'orders', schema: 'public' }])).toEqual({ name: 'orders', schema: 'public' });
    expect(firstTable([])).toBeUndefined();
    const read = doc([{ table: 'public.orders', role: 'anon', select: {} }, { table: 'public.orders', role: 'user' }]);
    expect(rolesReading(read, { name: 'orders', schema: 'public' })).toEqual(['anon']);
  });
});
