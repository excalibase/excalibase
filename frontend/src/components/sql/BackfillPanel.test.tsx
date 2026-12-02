import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BackfillPanel } from './BackfillPanel';
import { api } from '../../api/client';
import type { Backfill } from '../../types/backfill';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const BASE = '/schema/p1/backfills';

const job = (over: Partial<Backfill> = {}): Backfill => ({
  id: 'bf-1', table: 'orders', sql: 'UPDATE orders SET total = 0', status: 'running', rowsDone: 1500, batches: 3,
  progress: 0.4, batchSize: 500, pauseMs: 0, stopRequested: false, createdAt: '2026-12-02T10:00:00Z', updatedAt: '2026-12-02T10:00:05Z', ...over,
});

function renderPanel(jobs: Backfill[], sql = 'UPDATE orders SET total = 0 WHERE total IS NULL') {
  vi.mocked(api.get).mockResolvedValue({ data: jobs } as never);
  vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(<QueryClientProvider client={client}><BackfillPanel projectId="p1" getSql={() => sql} /></QueryClientProvider>);
}

describe('BackfillPanel', () => {
  beforeEach(() => vi.clearAllMocks());

  test('starts the statement with the chosen batch size and pause', async () => {
    renderPanel([]);
    await userEvent.clear(screen.getByLabelText(/Rows per batch/));
    await userEvent.type(screen.getByLabelText(/Rows per batch/), '250');
    await userEvent.type(screen.getByLabelText(/Pause between batches/), '100');
    await userEvent.click(screen.getByTestId('start-backfill'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(BASE, { sql: 'UPDATE orders SET total = 0 WHERE total IS NULL', batchSize: 250, pauseMs: 100 }));
  });

  test('shows the server reason when it refuses', async () => {
    renderPanel([]);
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'the table needs a single-column primary key' } } });
    await userEvent.click(screen.getByTestId('start-backfill'));
    expect(await screen.findByRole('alert')).toHaveTextContent('single-column primary key');
  });

  test('shows progress for a running backfill and stops it', async () => {
    renderPanel([job()]);
    const bar = await screen.findByRole('progressbar');
    expect(bar).toHaveAttribute('aria-valuenow', '40');
    expect(screen.getByText(/1,500 rows changed in 3 batches, 40%/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Stop' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${BASE}/bf-1/stop`));
  });

  test('says when it is waiting for a lock', async () => {
    renderPanel([job({ status: 'waiting_for_lock', message: 'waiting for a lock the table is held by' })]);
    expect(await screen.findByText('Waiting for a lock')).toBeInTheDocument();
    expect(screen.getByText(/held by/)).toBeInTheDocument();
  });

  test('a stopped backfill can be continued, and a finished one cannot', async () => {
    renderPanel([job({ id: 'bf-1', status: 'stopped' }), job({ id: 'bf-2', status: 'done', progress: 1 })]);
    const buttons = await screen.findAllByRole('button', { name: 'Continue' });
    expect(buttons).toHaveLength(1);
    expect(screen.queryByRole('button', { name: 'Stop' })).not.toBeInTheDocument();
    await userEvent.click(buttons[0]);
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${BASE}/bf-1/continue`));
  });

  test('a key without a fraction shows no bar', async () => {
    renderPanel([job({ progress: null })]);
    expect(await screen.findByTestId('backfill-row')).toBeInTheDocument();
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument();
  });
});
