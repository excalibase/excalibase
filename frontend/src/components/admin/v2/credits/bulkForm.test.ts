import { describe, test, expect } from 'vitest';
import { campaignKeyValid, centsFromDollars, emptyBulkForm, filterOf, grantProblem } from './bulkForm';

const good = { ...emptyBulkForm, createdBefore: '2026-12-20', campaign: 'dec-2026-goodwill', amount: '100', reason: 'December goodwill credit' };

describe('Bulk grant form rules', () => {
  test('cents come from whole cents only', () => {
    expect(centsFromDollars('100')).toBe(10_000);
    expect(centsFromDollars('12.50')).toBe(1250);
    expect(centsFromDollars('0.01')).toBe(1);
    expect(centsFromDollars('1.005')).toBeNull();
    expect(centsFromDollars('0')).toBeNull();
    expect(centsFromDollars('-5')).toBeNull();
    expect(centsFromDollars('abc')).toBeNull();
  });

  test('the filter is the chosen day at midnight UTC, and absent until a day is chosen', () => {
    expect(filterOf(good)).toEqual({ createdBefore: '2026-12-20T00:00:00Z', excludeGranted: false });
    expect(filterOf({ ...good, excludeGranted: true })?.excludeGranted).toBe(true);
    expect(filterOf(emptyBulkForm)).toBeNull();
  });

  test('a campaign key is 3 to 64 letters, digits and . _ : -', () => {
    for (const key of ['dec-2026', 'a.b_c:d-e', 'ABC']) expect(campaignKeyValid(key)).toBe(true);
    for (const key of ['', 'ab', 'dec 2026', '-lead', 'x'.repeat(65), 'a/b']) expect(campaignKeyValid(key)).toBe(false);
  });

  test('the first problem is named in the order the fields are filled', () => {
    expect(grantProblem(good)).toBeNull();
    expect(grantProblem({ ...good, campaign: '' })).toMatch(/key/);
    expect(grantProblem({ ...good, campaign: 'a b' })).toMatch(/3 to 64/);
    expect(grantProblem({ ...good, amount: '1.005' })).toMatch(/dollars and cents/);
    expect(grantProblem({ ...good, reason: '   short ' })).toMatch(/at least 8/);
  });
});
