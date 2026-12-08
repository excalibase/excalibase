import { describe, test, expect, beforeEach, afterEach, vi } from 'vitest';
import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BackfillPanel } from './BackfillPanel';
import { api } from '../../api/client';
import type { Backfill } from '../../types/backfill';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const BASE = '/schema/p1/backfills';
const STOP = 'Stop backfill of orders';
const CONTINUE = 'Continue backfill of orders';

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
  afterEach(() => vi.useRealTimers());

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
    const bar = await screen.findByRole('progressbar', { name: 'Progress of orders' });
    expect(bar).toHaveValue(40);
    expect(screen.getByText(/1,500 rows changed in 3 batches, 40%/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: STOP }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${BASE}/bf-1/stop`));
  });

  test('says when it is waiting for a lock', async () => {
    renderPanel([job({ status: 'waiting_for_lock', message: 'waiting for a lock the table is held by' })]);
    expect(await screen.findByText('Waiting for a lock')).toBeInTheDocument();
    expect(screen.getByText(/held by/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: STOP })).toBeEnabled();
  });

  test('a backfill asked to stop says so and cannot be stopped again', async () => {
    renderPanel([job({ stopRequested: true })]);
    expect(await screen.findByText('Running (stopping)')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: STOP })).toBeDisabled();
  });

  test('a failed backfill can be continued', async () => {
    renderPanel([job({ status: 'failed', message: 'deadlock detected' })]);
    await userEvent.click(await screen.findByRole('button', { name: CONTINUE }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${BASE}/bf-1/continue`));
  });

  test('a refused continue shows the server reason', async () => {
    renderPanel([job({ status: 'stopped' })]);
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'this table already has a backfill running' } } });
    await userEvent.click(await screen.findByRole('button', { name: CONTINUE }));
    expect(await screen.findByRole('alert')).toHaveTextContent('this table already has a backfill running');
  });

  test('a refused stop shows the server reason', async () => {
    renderPanel([job()]);
    vi.mocked(api.post).mockRejectedValue({ response: { status: 404, data: { error: 'no such backfill' } } });
    await userEvent.click(await screen.findByRole('button', { name: STOP }));
    expect(await screen.findByRole('alert')).toHaveTextContent('no such backfill');
  });

  test('stop and continue are off while their request is on its way', async () => {
    renderPanel([job({ id: 'bf-1' }), job({ id: 'bf-2', status: 'stopped' })]);
    vi.mocked(api.post).mockReturnValue(new Promise(() => undefined) as never);
    const stop = await screen.findByRole('button', { name: STOP });
    const resume = screen.getByRole('button', { name: CONTINUE });
    await userEvent.click(stop);
    await waitFor(() => expect(stop).toBeDisabled());
    await userEvent.click(resume);
    await waitFor(() => expect(resume).toBeDisabled());
  });

  test('says so when the list of backfills cannot be loaded', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 500, data: { error: 'the database is paused' } } });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(<QueryClientProvider client={client}><BackfillPanel projectId="p1" getSql={() => ''} /></QueryClientProvider>);
    expect(await screen.findByRole('alert')).toHaveTextContent('the database is paused');
  });

  test('polls while a backfill is active and stops polling once it is finished', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    renderPanel([job()]);
    await screen.findByTestId('backfill-row');
    expect(api.get).toHaveBeenCalledTimes(1);
    vi.mocked(api.get).mockResolvedValue({ data: [job({ status: 'done', progress: 1 })] } as never);
    await act(() => vi.advanceTimersByTimeAsync(2100));
    await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
    expect(await screen.findByText('Done')).toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(api.get).toHaveBeenCalledTimes(2);
  });

  test('a stopped backfill can be continued, and a finished one cannot', async () => {
    renderPanel([job({ id: 'bf-1', status: 'stopped' }), job({ id: 'bf-2', status: 'done', progress: 1 })]);
    const buttons = await screen.findAllByRole('button', { name: CONTINUE });
    expect(buttons).toHaveLength(1);
    expect(screen.queryByRole('button', { name: STOP })).not.toBeInTheDocument();
    await userEvent.click(buttons[0]);
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${BASE}/bf-1/continue`));
  });

  test('a key without a fraction shows no bar', async () => {
    renderPanel([job({ progress: null })]);
    expect(await screen.findByTestId('backfill-row')).toBeInTheDocument();
    expect(screen.queryByRole('progressbar')).not.toBeInTheDocument();
  });

  // EXC-973: an offer from the SQL advice prefills the panel, and nothing starts until the user runs it.
  test('an offer prefills the statement and batch settings and starts nothing by itself', async () => {
    const offer = { sql: 'UPDATE orders SET a = 1 WHERE a IS NULL', batchSize: 500, pauseMs: 20 };
    vi.mocked(api.get).mockResolvedValue({ data: [] } as never);
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    render(<QueryClientProvider client={client}><BackfillPanel projectId="p1" getSql={() => 'SELECT 1'} offer={offer} /></QueryClientProvider>);

    expect(screen.getByTestId('backfill-offer')).toHaveTextContent('UPDATE orders SET a = 1 WHERE a IS NULL');
    expect(screen.getByLabelText(/Rows per batch/)).toHaveValue(500);
    expect(screen.getByLabelText(/Pause between batches/)).toHaveValue(20);
    expect(api.post).not.toHaveBeenCalled();

    await userEvent.click(screen.getByTestId('start-backfill'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(BASE, offer));
  });

  test('clearing the offer goes back to the editor statement', async () => {
    const offer = { sql: 'UPDATE orders SET a = 1', batchSize: 500, pauseMs: 0 };
    vi.mocked(api.get).mockResolvedValue({ data: [] } as never);
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    render(<QueryClientProvider client={client}><BackfillPanel projectId="p1" getSql={() => 'UPDATE t SET b = 2'} offer={offer} /></QueryClientProvider>);
    await userEvent.click(screen.getByRole('button', { name: 'Use the editor statement instead' }));
    expect(screen.queryByTestId('backfill-offer')).not.toBeInTheDocument();
    await userEvent.click(screen.getByTestId('start-backfill'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(BASE, { sql: 'UPDATE t SET b = 2', batchSize: 500, pauseMs: 0 }));
  });
});
