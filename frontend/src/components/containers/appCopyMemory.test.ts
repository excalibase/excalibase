import { expect, test } from 'vitest';
import { restartSummary } from './appCopy';

test('a container out of memory leads to support, not to a plan nobody can choose (EXC-1637)', () => {
  const app = { restarts: { count: 3, lastReason: 'OOMKilled' } } as unknown as Parameters<typeof restartSummary>[0];
  expect(restartSummary(app)?.detail).toContain('It ran out of its memory limit and was killed. Lower its memory use, or write to support.');
});
