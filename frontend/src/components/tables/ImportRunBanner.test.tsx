import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ImportRunBanner } from './ImportRunBanner';
import { api } from '../../api/client';
import type { ImportRun } from '../../api/tableImport';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
const gate = vi.hoisted(() => ({ ask: true }));
vi.mock('../../hooks/useProjectGate', () => ({ useProjectRead: () => ({ ask: gate.ask, blocked: !gate.ask }) }));

const run = (over: Partial<ImportRun> = {}): ImportRun =>
  ({ id: 'imp-1', status: 'RUNNING', accepted: true, schema: 'public', table: 'people', mode: 'create', ...over });
const answer = (...runs: ImportRun[]) => ({ data: runs }) as never;
const now = () => new Date().toISOString();

function show(pollMs = 10) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = vi.spyOn(client, 'invalidateQueries');
  render(
    <QueryClientProvider client={client}>
      <ImportRunBanner projectId="p1" pollMs={pollMs} />
    </QueryClientProvider>,
  );
  return invalidate;
}

beforeEach(() => {
  vi.resetAllMocks();
  localStorage.clear();
  gate.ask = true;
});

describe('ImportRunBanner', () => {
  test('a reloaded page finds the running import and follows it to its end', async () => {
    vi.mocked(api.get)
      .mockResolvedValueOnce(answer(run()))
      .mockResolvedValue(answer(run({ status: 'COMPLETED', rows: 12, finishedAt: now() })));
    const invalidate = show();
    expect(await screen.findByText(/Importing into public.people/)).toBeInTheDocument();
    expect(await screen.findByText(/Imported 12 rows into public.people/)).toBeInTheDocument();
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['schema-tables', 'p1'] }));
    expect(api.get).toHaveBeenCalledWith('/schema/p1/import/runs');
  });

  test('a failed import says why, and stays dismissed', async () => {
    vi.mocked(api.get).mockResolvedValue(
      answer(run({ status: 'FAILED', error: 'Nothing was imported.', finishedAt: now(), rowErrors: [{ line: 3, message: 'bad' }] })),
    );
    show();
    expect(await screen.findByText(/Nothing was imported/)).toBeInTheDocument();
    expect(screen.getByText(/line 3: bad/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(screen.queryByTestId('import-run-banner')).not.toBeInTheDocument();
    expect(localStorage.getItem('import-run-dismissed:p1')).toBe('imp-1');
  });

  test('an old result is not announced, and a role that cannot import asks nothing', async () => {
    vi.mocked(api.get).mockResolvedValue(answer(run({ status: 'COMPLETED', finishedAt: '2000-01-01T00:00:00Z' })));
    show();
    await waitFor(() => expect(api.get).toHaveBeenCalled());
    expect(screen.queryByTestId('import-run-banner')).not.toBeInTheDocument();
    vi.mocked(api.get).mockClear();
    gate.ask = false;
    show();
    await new Promise((resolve) => setTimeout(resolve, 40));
    expect(api.get).not.toHaveBeenCalled();
  });

  test('an import answered on the spot is not announced, and one is once it is left running', async () => {
    vi.mocked(api.get)
      .mockResolvedValueOnce(answer(run({ accepted: undefined })))
      .mockResolvedValue(answer(run()));
    show();
    await waitFor(() => expect(api.get).toHaveBeenCalled());
    expect(screen.queryByTestId('import-run-banner')).not.toBeInTheDocument();
    expect(await screen.findByText(/Importing into public.people/)).toBeInTheDocument();
    vi.mocked(api.get).mockResolvedValue(answer(run({ status: 'FAILED', accepted: undefined, finishedAt: now() })));
    await waitFor(() => expect(screen.queryByTestId('import-run-banner')).not.toBeInTheDocument());
  });

  test('an unsettled import says not to run it again, also behind a newer import', async () => {
    const newer = run({ id: 'imp-2', table: 'orders', status: 'COMPLETED', rows: 3, finishedAt: now() });
    vi.mocked(api.get).mockResolvedValue(answer(newer, run({ checking: true })));
    show();
    expect(
      await screen.findByText('Checking whether the import into public.people was saved. Do not run it again yet.'),
    ).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Dismiss' })).not.toBeInTheDocument();
  });

  test('a checked import found saved says so, and the table list is read again', async () => {
    vi.mocked(api.get)
      .mockResolvedValueOnce(answer(run({ checking: true })))
      .mockResolvedValue(answer(run({ checking: true, status: 'COMPLETED', finishedAt: now() })));
    const invalidate = show();
    expect(
      await screen.findByText('The import into public.people finished. Check the table for the row count.'),
    ).toBeInTheDocument();
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['schema-tables', 'p1'] }));
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(screen.queryByTestId('import-run-banner')).not.toBeInTheDocument();
  });

  test('a second dismissal does not bring the first banner back', async () => {
    const failed = (id: string, table: string) =>
      run({ id, table, status: 'FAILED', checking: true, error: 'Nothing was imported.', finishedAt: now() });
    vi.mocked(api.get).mockResolvedValue(answer(failed('imp-2', 'orders'), failed('imp-1', 'people')));
    show();
    fireEvent.click(await screen.findByRole('button', { name: 'Dismiss' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Dismiss' }));
    expect(screen.queryByTestId('import-run-banner')).not.toBeInTheDocument();
    expect(localStorage.getItem('import-run-dismissed:p1')).toBe('imp-1,imp-2');
  });
});
