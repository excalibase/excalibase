import { describe, expect, test } from 'vitest';
import { shouldRetryStatus, statusRetryDelay, MAX_STATUS_RETRIES } from './statusRetry';

const refused = (status: number, retryAfter?: string) => ({
  response: { status, headers: retryAfter === undefined ? {} : { 'retry-after': retryAfter } },
});

describe('shouldRetryStatus', () => {
  test('retries a rate limit, a server error and a lost connection', () => {
    expect(shouldRetryStatus(0, refused(429))).toBe(true);
    expect(shouldRetryStatus(0, refused(503))).toBe(true);
    expect(shouldRetryStatus(0, new Error('Network Error'))).toBe(true);
  });

  test('does not retry an answer that will not change', () => {
    expect(shouldRetryStatus(0, refused(400))).toBe(false);
    expect(shouldRetryStatus(0, refused(401))).toBe(false);
    expect(shouldRetryStatus(0, refused(404))).toBe(false);
  });

  test('stops after the last retry', () => {
    expect(shouldRetryStatus(MAX_STATUS_RETRIES - 1, refused(429))).toBe(true);
    expect(shouldRetryStatus(MAX_STATUS_RETRIES, refused(429))).toBe(false);
  });
});

describe('statusRetryDelay', () => {
  test('waits as long as Retry-After says', () => {
    expect(statusRetryDelay(0, refused(429, '12'))).toBe(12_000);
    expect(statusRetryDelay(3, refused(429, '12'))).toBe(12_000);
  });

  test('never waits past twenty seconds, whatever the header says', () => {
    expect(statusRetryDelay(0, refused(429, '3600'))).toBe(20_000);
  });

  test('ignores a Retry-After that is not a number of seconds', () => {
    expect(statusRetryDelay(0, refused(429, 'Wed, 21 Oct 2026 07:28:00 GMT'))).toBe(1_000);
    expect(statusRetryDelay(0, refused(429, '-5'))).toBe(1_000);
  });

  test('backs off 1, 2, 4, 8 seconds when the server names no time', () => {
    expect([0, 1, 2, 3].map((n) => statusRetryDelay(n, refused(503)))).toEqual([1_000, 2_000, 4_000, 8_000]);
    expect(statusRetryDelay(9, new Error('Network Error'))).toBe(8_000);
  });
});
