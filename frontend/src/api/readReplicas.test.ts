import { describe, test, expect } from 'vitest';
import { promotionRefetchInterval } from './readReplicas';

const query = (state: { data?: { state: string }; error?: unknown }) => ({ state }) as never;

describe('promotionRefetchInterval', () => {
  test('keeps polling while it is pending or running', () => {
    expect(promotionRefetchInterval(query({ data: { state: 'running' } }))).toBe(2000);
    expect(promotionRefetchInterval(query({ data: { state: 'pending' } }))).toBe(2000);
    expect(promotionRefetchInterval(query({}))).toBe(2000);
  });

  test('stops once it is done or failed', () => {
    expect(promotionRefetchInterval(query({ data: { state: 'done' } }))).toBe(false);
    expect(promotionRefetchInterval(query({ data: { state: 'failed' } }))).toBe(false);
  });

  test('stops on an error such as a 404, which a poll would only repeat', () => {
    expect(promotionRefetchInterval(query({ error: new Error('404') }))).toBe(false);
    expect(promotionRefetchInterval(query({ data: { state: 'running' }, error: new Error('500') }))).toBe(false);
  });
});
