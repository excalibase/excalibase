import { describe, expect, it } from 'vitest';
import { alertName } from './alerts';

describe('alertName', () => {
  it('names a reached mail limit', () => {
    expect(alertName('mail.budget.reset')).toBe('Email');
  });
});
