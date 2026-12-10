import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, act } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { MigrationsPage } from './MigrationsPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const applied = {
  id: 'm1', projectId: 'p1', version: 'V1', name: 'init', description: 'first tables', sql: 'select 1',
  status: 'APPLIED', appliedAt: '2026-10-01T12:00:00Z', executionTimeMs: 12, checksum: 'abcdef0123',
};

function renderPage(history: unknown[] = [applied]) {
  vi.mocked(api.get).mockResolvedValue({ data: history } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/migrations']}>
        <Routes>
          <Route path="/project/:projectId/migrations" element={<MigrationsPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function applyNamed(name: string) {
  await userEvent.click(screen.getByRole('button', { name: /New Migration/ }));
  await userEvent.type(screen.getByLabelText(/Name \*/), name);
  await userEvent.click(screen.getByRole('button', { name: 'Apply Migration' }));
}

const pendingPlan = (item: Record<string, unknown>) => ({ data: { migrations: [{ version: 'V2', checksum: 'c', state: 'pending', ...item }] } }) as never;

describe('MigrationsPage', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists the applied migrations', async () => {
    renderPage();
    expect(await screen.findByText('init')).toBeInTheDocument();
    expect(screen.getByText('first tables')).toBeInTheDocument();
    expect(screen.getByText('abcdef01')).toBeInTheDocument();
  });

  test('a pending migration with no advice is reviewed, then applied', async () => {
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({})).mockResolvedValueOnce({ data: { ...applied, version: 'V2' } } as never);
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_orders');

    expect(await screen.findByText('V2 applied in 12ms')).toBeInTheDocument();
    expect(api.post).toHaveBeenNthCalledWith(1, '/provision/p1/migrations/pending', { migrations: [expect.objectContaining({ version: 'V2' })] });
    expect(api.post).toHaveBeenNthCalledWith(2, '/provision/p1/migrations', expect.objectContaining({ version: 'V2' }));
  });

  test('risky SQL shows the warning and applies only after Run anyway', async () => {
    const advice = [{ code: 'index_locks_writes', severity: 'lock', message: 'blocks writes while it builds', statement: 1 }];
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({ advice, safeSql: 'CREATE INDEX CONCURRENTLY i ON t (a)' }))
      .mockResolvedValueOnce({ data: { ...applied, version: 'V2' } } as never);
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_index');

    expect(await screen.findByText(/blocks writes while it builds/)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
    await userEvent.click(screen.getByRole('button', { name: 'Run anyway' }));
    expect(await screen.findByText('V2 applied in 12ms')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(2);
  });

  test('a version already applied with other SQL is refused before anything runs', async () => {
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({ state: 'drifted', appliedChecksum: 'deadbeef' }));
    renderPage();
    await screen.findByText('init');
    await applyNamed('edited');

    expect(await screen.findByText(/applied with different SQL/)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
  });

  test('a version already applied is refused before anything runs', async () => {
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({ state: 'applied' }));
    renderPage();
    await screen.findByText('init');
    await applyNamed('again');

    expect(await screen.findByText(/already applied/)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
  });

  test('the next version skips failed attempts and the history shows who applied each', async () => {
    renderPage([{ ...applied, appliedBy: 'user-7' }, { ...applied, id: 'm2', version: 'V2', status: 'FAILED', name: 'broken' }]);
    expect(await screen.findByText('user-7')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: /New Migration/ }));
    expect(screen.getByLabelText(/Version \*/)).toHaveValue('V2');
  });

  test("a refused apply shows the server's reason", async () => {
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({})).mockRejectedValueOnce({
      message: 'Request failed with status code 409',
      response: { status: 409, data: { error: 'version V2 was already applied' } },
    });
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_orders');

    expect(await screen.findByText('version V2 was already applied')).toBeInTheDocument();
    expect(screen.queryByText(/status code/)).not.toBeInTheDocument();
    expect(api.post).toHaveBeenLastCalledWith('/provision/p1/migrations', expect.objectContaining({ version: 'V2', name: 'add_orders' }));
  });

  test('a migration that ran and failed shows its error and keeps the form open', async () => {
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({ version: 'V1' })).mockResolvedValueOnce({ data: { ...applied, status: 'FAILED', errorMessage: 'syntax error' } } as never);
    renderPage([]);
    await screen.findByText(/No migrations applied yet/);
    await applyNamed('broken');

    expect(await screen.findByText('syntax error')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Apply Migration' })).toBeInTheDocument();
  });

  test('a migration that applied closes the form and says how long it took', async () => {
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({})).mockResolvedValueOnce({ data: { ...applied, version: 'V2' } } as never);
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_orders');

    expect(await screen.findByText('V2 applied in 12ms')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Apply Migration' })).not.toBeInTheDocument();
  });

  test('editing the SQL after the review withdraws it: Run anyway cannot apply unreviewed SQL', async () => {
    const advice = [{ code: 'index_locks_writes', severity: 'lock', message: 'blocks writes while it builds', statement: 1 }];
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({ advice }));
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_index');
    expect(await screen.findByText(/blocks writes while it builds/)).toBeInTheDocument();

    await userEvent.type(screen.getByLabelText(/SQL \*/), ' DROP TABLE users;');

    expect(screen.queryByRole('button', { name: 'Run anyway' })).not.toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
  });

  test('Run anyway applies the SQL that was reviewed', async () => {
    const advice = [{ code: 'index_locks_writes', severity: 'lock', message: 'blocks writes while it builds', statement: 1 }];
    vi.mocked(api.post).mockResolvedValueOnce(pendingPlan({ advice })).mockResolvedValueOnce({ data: { ...applied, version: 'V2' } } as never);
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_index');
    await screen.findByText(/blocks writes while it builds/);
    const reviewed = (screen.getByLabelText(/SQL \*/) as HTMLTextAreaElement).value;

    await userEvent.click(screen.getByRole('button', { name: 'Run anyway' }));

    expect(await screen.findByText('V2 applied in 12ms')).toBeInTheDocument();
    expect(api.post).toHaveBeenLastCalledWith('/provision/p1/migrations', expect.objectContaining({ sql: reviewed }));
  });

  test('cancelling while the review is running applies nothing', async () => {
    let finishReview: (value: never) => void = () => undefined;
    vi.mocked(api.post).mockReturnValueOnce(new Promise((resolve) => { finishReview = resolve; }) as never);
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_orders');
    expect(screen.getByRole('button', { name: 'Working…' })).toBeDisabled();

    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    await act(async () => { finishReview(pendingPlan({})); });

    expect(screen.queryByRole('button', { name: 'Apply Migration' })).not.toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
  });
  test('typing into the SQL while the review runs withdraws it: nothing is applied', async () => {
    let finishReview: (value: never) => void = () => undefined;
    vi.mocked(api.post).mockReturnValueOnce(new Promise((resolve) => { finishReview = resolve; }) as never);
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_orders');

    await userEvent.type(screen.getByLabelText(/SQL \*/), ' -- fixed');
    await act(async () => { finishReview(pendingPlan({})); });

    expect(api.post).toHaveBeenCalledTimes(1);
    expect(screen.queryByText(/V2 applied/)).not.toBeInTheDocument();
  });

  test('reopening the form after cancelling a review that never answers is not stuck on Working', async () => {
    vi.mocked(api.post).mockReturnValueOnce(new Promise(() => undefined) as never);
    renderPage();
    await screen.findByText('init');
    await applyNamed('add_orders');
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));

    await userEvent.click(screen.getByRole('button', { name: /New Migration/ }));
    await userEvent.type(screen.getByLabelText(/Name \*/), 'again');

    expect(screen.getByRole('button', { name: 'Apply Migration' })).toBeEnabled();
  });
});
