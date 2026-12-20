import { describe, test, expect } from 'vitest';
import { creditsPollInterval } from './credits';

const overview = (state: string) => ({ trial: { state } }) as never;

describe('credit balance polling (EXC-1035 U3)', () => {
  test('is read again while the sign-up credit is being added, so the page catches up by itself', () => {
    expect(creditsPollInterval(overview('pending'))).toBe(10_000);
  });

  test('is left alone otherwise', () => {
    for (const state of ['none', 'needs_terms', 'granted', 'refused']) expect(creditsPollInterval(overview(state))).toBe(false);
    expect(creditsPollInterval(undefined)).toBe(false);
  });
});
