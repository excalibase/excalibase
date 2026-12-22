import { describe, test, expect } from 'vitest';
import { connectionsLabel } from './connectionsLabel';

describe('connectionsLabel', () => {
  test('sessions in use against the database limit', () => {
    expect(connectionsLabel(2, 60)).toBe('2 of 60');
  });
  test('an unknown limit is a dash, never a guessed number', () => {
    expect(connectionsLabel(2, null)).toBe('2 of —');
    expect(connectionsLabel(2, undefined)).toBe('2 of —');
  });
  test('no reading is no label', () => {
    expect(connectionsLabel(null, 60)).toBeNull();
  });
});
