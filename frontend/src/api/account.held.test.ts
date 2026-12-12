import { afterEach, describe, expect, test, vi } from 'vitest';
import { confirmTokenHeld, heldConfirmToken, holdConfirmToken } from './account';

vi.mock('./client', () => ({ api: {} }));

const KEY = 'email-change-confirm';
const HOUR = 60 * 60 * 1000;

afterEach(() => {
  vi.useRealTimers();
  sessionStorage.clear();
});

describe('a confirm link kept for one sign-in', () => {
  test('is kept for as long as the link works', () => {
    vi.useFakeTimers({ now: 1_000_000 });
    holdConfirmToken('abc123');
    vi.setSystemTime(1_000_000 + HOUR - 1000);
    expect(heldConfirmToken()).toBe('abc123');
    expect(confirmTokenHeld()).toBe(true);
  });

  test('is let go once the link has expired, so an unrelated sign-in later is not sent to confirm', () => {
    vi.useFakeTimers({ now: 1_000_000 });
    holdConfirmToken('abc123');
    vi.setSystemTime(1_000_000 + HOUR + 1000);
    expect(confirmTokenHeld()).toBe(false);
    expect(sessionStorage.getItem(KEY)).toBeNull();
  });

  test('anything else in its place is not a kept link', () => {
    for (const stored of ['abc123', '{"token":"abc123"}', '{"token":"","at":1}', 'not json']) {
      sessionStorage.setItem(KEY, stored);
      expect(heldConfirmToken()).toBe('');
      expect(sessionStorage.getItem(KEY)).toBeNull();
    }
  });
});
