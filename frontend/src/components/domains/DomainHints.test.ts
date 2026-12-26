import { describe, expect, it } from 'vitest';
import { bareDomain } from './DomainHints';

describe('bareDomain', () => {
  it('names a bare domain of the customer', () => {
    expect(bareDomain('https://Example.com/')).toBe('example.com');
    expect(bareDomain('example.co.uk')).toBe('example.co.uk');
  });

  // Adding www in front of these would only be refused again.
  it('offers nothing for a single label or a platform domain', () => {
    for (const host of ['localhost', 'excalibase.io', 'excalibase.com', 'excalibase.co.uk']) {
      expect(bareDomain(host)).toBeNull();
    }
  });
});
