import { describe, expect, test } from 'vitest';
import { confirmWord, keyAge, promoteOpensAt, retireAfterOf } from './signingKeyView';

const NOW = Date.parse('2026-12-06T12:00:00Z');

describe('how a signing key is described', () => {
  test('its age is said in whole days, hours and minutes', () => {
    expect(keyAge('2026-12-06T11:59:30Z', NOW)).toBe('less than a minute');
    expect(keyAge('2026-12-06T11:15:00Z', NOW)).toBe('45 minutes');
    expect(keyAge('2026-12-06T07:00:00Z', NOW)).toBe('5 hours');
    expect(keyAge('2026-11-26T12:00:00Z', NOW)).toBe('10 days');
    expect(keyAge('2026-12-05T12:00:00Z', NOW)).toBe('1 day');
  });

  test('an age that cannot be read says so, and a time with no zone is not guessed', () => {
    expect(keyAge('2026-12-06 11:00:00', NOW)).toBe('unknown');
    expect(keyAge(undefined, NOW)).toBe('unknown');
  });

  test('a staged key may sign 30 minutes after it was published', () => {
    expect(promoteOpensAt('2026-12-06T10:00:00Z')).toBe(Date.parse('2026-12-06T10:30:00Z'));
    expect(Number.isNaN(promoteOpensAt('nonsense'))).toBe(true);
  });

  test('the previous key is accepted until retire_after, and the Go zero time means none', () => {
    expect(retireAfterOf({ retire_after: '2026-12-06T13:05:00Z' })).toBe(Date.parse('2026-12-06T13:05:00Z'));
    expect(retireAfterOf({ retire_after: '0001-01-01T00:00:00Z' })).toBeNull();
    expect(retireAfterOf({})).toBeNull();
  });

  test('the word that confirms an action is its name, and the server word for an emergency', () => {
    expect(confirmWord('promote')).toBe('promote');
    expect(confirmWord('stage')).toBe('stage');
    expect(confirmWord('retire')).toBe('retire');
    expect(confirmWord('emergency')).toBe('expire-access-tokens');
  });
});
