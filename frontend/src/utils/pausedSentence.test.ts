import { describe, expect, it } from 'vitest';
import { pausedSentence } from './pausedSentence';

const plain = 'This database is paused. Click Resume to bring it back online.';

describe('pausedSentence', () => {
  it.each([
    ['idle', 'idle'],
    ['idle_7d', 'idle'],
    ['manual', 'manual'],
    ['tier_limit', 'plan limit'],
    ['credits', 'credit used up'],
  ] as const)('says %s in plain words', (pauseReason, words) => {
    expect(pausedSentence({ pauseReason })).toBe(`This database is paused (${words}). Click Resume to bring it back online.`);
  });

  it.each(['left_to_customer', 'deletion', 'something_new', '', undefined])('leaves out the reason %s', (pauseReason) => {
    expect(pausedSentence({ pauseReason: pauseReason as never })).toBe(plain);
  });

  it('never reads a word every object carries as a reason', () => {
    expect(pausedSentence({ pauseReason: 'constructor' as never })).toBe(plain);
  });
});
