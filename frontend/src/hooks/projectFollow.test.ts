import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { api } from '../api/client';
import { followProject, projectOperationMessage, type ProjectOperation } from './projectFollow';

vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));

const read = (body: unknown) => vi.mocked(api.get).mockResolvedValueOnce({ data: body } as never);
const lost = (status?: number) =>
  vi.mocked(api.get).mockRejectedValueOnce(status === undefined ? new Error('Network Error') : { response: { status, data: {} } });
const shown = (err: unknown) => projectOperationMessage(err, 'The database could not be changed');
const RUNS = [['pause', 'PAUSING', 'PAUSED'], ['resume', 'RESUMING', 'ACTIVE'], ['deletion', 'PAUSING', 'PENDING_DELETION']] as const;
const LOSSES = RUNS.flatMap((run) => [undefined, 408, 429, 502, 524].map((status) => [...run, status] as const));

beforeEach(() => { vi.mocked(api.get).mockReset(); });
afterEach(() => { vi.useRealTimers(); });

// EXC-1656
describe('an answer that is lost while an operation goes on', () => {
  test.each(LOSSES)('%s: one lost answer changes nothing (%s, %s, %s)', async (operation, goingOn, done, status) => {
    read({ status: goingOn });
    lost(status);
    read({ status: done });
    expect((await followProject('p1', operation, 1)).status).toBe(done);
    expect(api.get).toHaveBeenCalledTimes(3);
  });

  test('all answers lost for a minute, then the pause ends', async () => {
    vi.useFakeTimers();
    for (let i = 0; i < 20; i++) lost();
    read({ status: 'PAUSED' });
    const end = followProject('p1', 'pause', 3000);
    await vi.advanceTimersByTimeAsync(61_000);
    expect((await end).status).toBe('PAUSED');
  });

  test.each(RUNS)('%s: no answer until it stops asking says it cannot see, not that it failed', async (operation) => {
    vi.useFakeTimers();
    vi.mocked(api.get).mockRejectedValue(new Error('Network Error'));
    const end = followProject('p1', operation, 3000).catch(shown);
    await vi.advanceTimersByTimeAsync(21 * 60_000);
    expect(await end).toBe(`Studio cannot see how far the ${operation} is. It may still be running; reload the page to see its state.`);
  });

  test('a pause that really fails after a lost answer still says why', async () => {
    lost();
    read({ status: 'ACTIVE', failureReason: 'the backup did not complete' });
    expect(await followProject('p1', 'pause', 1).catch(shown)).toBe('the backup did not complete');
  });

  test.each([['pause', 401], ['resume', 403], ['pause', 404]] as Array<[ProjectOperation, number]>)('%s: a read refused with %s is not asked again', async (operation, status) => {
    lost(status);
    expect(await followProject('p1', operation, 1).catch(shown)).toMatch(/^Studio cannot see how far/);
    expect(api.get).toHaveBeenCalledTimes(1);
  });

  test('an empty answer is asked again', async () => {
    read('');
    read(null);
    read({ status: 'PAUSED' });
    expect((await followProject('p1', 'pause', 1)).status).toBe('PAUSED');
  });
});
