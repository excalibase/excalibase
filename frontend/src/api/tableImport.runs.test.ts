import { describe, test, expect, beforeEach, vi } from 'vitest';
import { followImportRun, importTable, importErrorOf, type ImportRun } from './tableImport';
import { api } from './client';
import { reloadWouldLoseWork } from '../utils/reloadSafety';

vi.mock('./client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const options = { schema: 'public', table: 't', mode: 'create' as const, hasHeader: true, columns: [] };
const sheets = { kind: 'sheets' as const, url: 'https://docs.google.com/spreadsheets/d/x' };
const run = (over: Partial<ImportRun> = {}): ImportRun =>
  ({ id: 'imp-1', status: 'RUNNING', schema: 'public', table: 't', mode: 'create', ...over });

beforeEach(() => vi.resetAllMocks());

describe('importTable', () => {
  test('a quick import answers with its result and reads nothing back', async () => {
    vi.mocked(api.post).mockResolvedValue({ status: 201, data: { schema: 'public', table: 't', mode: 'create', rows: 2 } });
    await expect(importTable('p1', sheets, options)).resolves.toMatchObject({ rows: 2 });
    expect(api.get).not.toHaveBeenCalled();
  });

  test('a 202 is followed to the result, through a read that failed', async () => {
    vi.mocked(api.post).mockResolvedValue({ status: 202, data: run() });
    vi.mocked(api.get)
      .mockRejectedValueOnce(new Error('proxy cut'))
      .mockResolvedValueOnce({ data: run() })
      .mockResolvedValue({ data: run({ status: 'COMPLETED', rows: 9 }) });
    const onRunning = vi.fn();
    await expect(importTable('p1', sheets, options, undefined, { onRunning, pollMs: 5 })).resolves.toEqual({
      schema: 'public', table: 't', mode: 'create', rows: 9,
    });
    // Told at the 202 and after each read that still finds it running.
    expect(onRunning.mock.calls.map(([seen]) => seen.status)).toEqual(['RUNNING', 'RUNNING']);
    expect(api.get).toHaveBeenLastCalledWith('/schema/p1/import/runs/imp-1');
  });

  test.each(['FAILED', 'UNKNOWN'] as const)('a run that ends %s fails with its sentence and rows', async (status) => {
    const rowErrors = [{ line: 3, message: 'not a number' }];
    vi.mocked(api.get).mockResolvedValue({ data: run({ status, error: 'refused', rowErrors }) });
    const failure = await followImportRun('p1', run(), 5).catch(importErrorOf);
    expect(failure).toEqual({ message: 'refused', rowErrors });
  });

  test('a run that can no longer be read stops being asked for', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 404, data: { error: 'import not found' } } });
    await expect(followImportRun('p1', run(), 5)).rejects.toBeTruthy();
    expect(api.get).toHaveBeenCalledTimes(1);
  });
});

// The upload is not a query mutation: without its own hold a failed panel load would reload over it.
describe('a table import and the automatic reload', () => {
  const start = () => importTable('p1', { kind: 'sheets', url: 'u' }, { table: 't' } as never);

  test.each([
    ['ends well', (answer: { ok: (v: unknown) => void }) => answer.ok({ status: 201, data: {} })],
    ['is refused', (answer: { fail: (e: Error) => void }) => answer.fail(new Error('refused'))],
  ])('holds the reload off until the import %s', async (_, finish) => {
    const answer = {} as { ok: (v: unknown) => void; fail: (e: Error) => void };
    vi.mocked(api.post).mockReturnValue(new Promise((ok, fail) => Object.assign(answer, { ok, fail })));

    const running = start().catch(() => undefined);
    expect(reloadWouldLoseWork()).toBe(true);
    finish(answer);
    await running;

    expect(reloadWouldLoseWork()).toBe(false);
  });
});
