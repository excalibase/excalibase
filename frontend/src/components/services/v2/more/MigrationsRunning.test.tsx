import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { act, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { toast } from 'sonner';
import { api } from '../../../../api/client';
import { database, plane, renderTab, resetPlane } from '../dbTabTestKit';
import { MigrationsView } from './MigrationsView';
import { MIGRATION_POLL_MS } from '../../../../hooks/useMigrations';

vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const APPLIED = { id: 'm1', projectId: 'p1', version: 'V1', name: 'init', sql: 'x', status: 'APPLIED', appliedAt: '2026-12-01T10:00:00Z', executionTimeMs: 12, checksum: 'abcdef1234567890' };
const RUNNING = { id: 'm2', projectId: 'p1', version: 'V2', name: 'big_index', sql: 'y', status: 'RUNNING', startedAt: '2026-12-02T10:00:00Z', executionTimeMs: 0, checksum: 'ffffffff00' };
const DONE = { ...RUNNING, status: 'APPLIED', appliedAt: '2026-12-02T10:00:00Z', executionTimeMs: 61000 };

beforeEach(() => {
  resetPlane();
  plane.routes['/provision/p1'] = database();
  vi.useFakeTimers({ shouldAdvanceTime: true });
});
afterEach(() => vi.useRealTimers());

const listCalls = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/provision/p1/migrations').length;

describe('a migration that runs in the background', () => {
  test('shows RUNNING with its start, polls, and shows the result when it ends', async () => {
    plane.routes['/provision/p1/migrations'] = [APPLIED, RUNNING];
    renderTab(<MigrationsView project={database()} />);
    const row = (await screen.findByText('big_index')).closest('tr') as HTMLElement;
    expect(within(row).getByText('Running')).toBeInTheDocument();
    expect(screen.getByText('1 applied')).toBeInTheDocument();

    plane.routes['/provision/p1/migrations'] = [APPLIED, DONE];
    await act(async () => { await vi.advanceTimersByTimeAsync(MIGRATION_POLL_MS + 100); });
    const after = (await screen.findByText('big_index')).closest('tr') as HTMLElement;
    expect(within(after).getByText('Applied')).toBeInTheDocument();
    expect(within(after).queryByText('Running')).toBeNull();
    expect(screen.getByText('2 applied')).toBeInTheDocument();
    expect(toast.success).toHaveBeenCalledWith('V2 applied');
    expect(toast.success).toHaveBeenCalledTimes(1);

    const reads = listCalls();
    await act(async () => { await vi.advanceTimersByTimeAsync(MIGRATION_POLL_MS * 3); });
    expect(listCalls()).toBe(reads);
  });

  test('a 202 from Apply says it is running instead of applied or failed', async () => {
    plane.routes['/provision/p1/migrations'] = [APPLIED];
    vi.mocked(api.post).mockImplementation(((url: string) => {
      if (url.endsWith('/pending')) return Promise.resolve({ data: { migrations: [{ version: 'V2', state: 'pending', checksum: 'c' }] } });
      return Promise.resolve({ data: RUNNING });
    }) as never);
    renderTab(<MigrationsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'New migration' }));
    expect(screen.getByLabelText('Version')).toHaveValue('V2');
    await userEvent.type(screen.getByLabelText('Name'), 'big_index');
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Apply migration' }));
    expect(await screen.findByText(/V2 is running/)).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  test('the next version skips the one still running', async () => {
    plane.routes['/provision/p1/migrations'] = [APPLIED, RUNNING];
    renderTab(<MigrationsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'New migration' }));
    expect(screen.getByLabelText('Version')).toHaveValue('V3');
  });
});
