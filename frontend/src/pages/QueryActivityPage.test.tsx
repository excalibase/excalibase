import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryActivityPage } from './QueryActivityPage';
import { api } from '../api/client';
import { toast } from '../utils/toast';
import type { ActivityReport } from '../utils/queryActivity';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('../utils/toast', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const START = '2026-12-08T10:00:00.123456Z';

function report(overrides: Partial<ActivityReport> = {}): ActivityReport {
  return {
    engine: 'postgresql',
    total: 2,
    canCancel: true,
    sessions: [
      { pid: 11, backendStart: START, role: 'shop_owner', state: 'idle in transaction', durationMs: 90_000, statementAvailable: true, statement: 'UPDATE stock SET n = n - $1 WHERE id = $2' },
      { pid: 12, backendStart: START, role: 'shop_app', state: 'active', waitEventType: 'Lock', waitEvent: 'transactionid', durationMs: 4200, blockedBy: [11], statementAvailable: false, note: 'statement text not available' },
    ],
    locks: [{ pid: 11, role: 'shop_owner', state: 'idle in transaction', blocking: [{ pid: 12, role: 'shop_app', state: 'active' }, { pid: 99, hidden: true }] }],
    ...overrides,
  };
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/proj-1/monitoring/activity']}>
        <Routes>
          <Route path="/project/:projectId/monitoring/activity" element={<QueryActivityPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('QueryActivityPage', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.get).mockResolvedValue({ data: report() } as never);
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
  });

  test('lists the sessions with how long they have run and what each waits for', async () => {
    renderPage();
    expect(await screen.findByText('UPDATE stock SET n = n - $1 WHERE id = $2')).toBeInTheDocument();
    expect(screen.getByText('1 min 30 s')).toBeInTheDocument();
    expect(screen.getByText('statement text not available')).toBeInTheDocument();
    expect(screen.getByText('active, waiting on a lock')).toBeInTheDocument();
    expect(api.get).toHaveBeenCalledWith('/provision/proj-1/activity/');
  });

  test('the lock tree shows who blocks whom, and a blocker outside the project by pid only', async () => {
    renderPage();
    const tree = await screen.findByRole('tree', { name: 'Who blocks whom' });
    expect(tree).toHaveTextContent('11');
    expect(tree).toHaveTextContent('12');
    expect(tree).toHaveTextContent('99');
    expect(tree).toHaveTextContent(/not a session of this project/i);
  });

  test('cancel asks first, then names the session by pid and backend start', async () => {
    renderPage();
    await screen.findByText('UPDATE stock SET n = n - $1 WHERE id = $2');
    fireEvent.click(screen.getAllByRole('button', { name: 'Cancel query' })[0]);
    fireEvent.click(await screen.findByRole('button', { name: 'Cancel it' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/proj-1/activity/cancel', { pid: 11, backendStart: START }));
  });

  test('a viewer reads the sessions but is not offered cancel', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: report({ canCancel: false }) } as never);
    renderPage();
    await screen.findByText('UPDATE stock SET n = n - $1 WHERE id = $2');
    expect(screen.queryByRole('button', { name: 'Cancel query' })).not.toBeInTheDocument();
  });

  test('a session that already left is said so, not shown as an error page', async () => {
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 409, data: { error: 'that query is no longer running' } } });
    renderPage();
    await screen.findByText('UPDATE stock SET n = n - $1 WHERE id = $2');
    fireEvent.click(screen.getAllByRole('button', { name: 'Cancel query' })[0]);
    fireEvent.click(await screen.findByRole('button', { name: 'Cancel it' }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith('that query is no longer running'));
  });

  test('a plan is asked for only on a statement that has text, and is shown as lines', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { rows: [['Seq Scan on stock'], ['  Filter: (id = $2)']] } } as never);
    renderPage();
    await screen.findByText('UPDATE stock SET n = n - $1 WHERE id = $2');
    expect(screen.getAllByRole('button', { name: 'Show plan' })).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: 'Show plan' }));
    expect(await screen.findByText(/Seq Scan on stock/)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/schema/proj-1/explain', { query: 'UPDATE stock SET n = n - $1 WHERE id = $2' });
  });

  test('says when only the longest of many sessions are listed', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: report({ total: 350 }) } as never);
    renderPage();
    expect(await screen.findByText(/Showing the 2 longest-running of 350/)).toBeInTheDocument();
  });

  test('a MySQL project is told the page is PostgreSQL only', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 409, data: { error: 'running queries are shown for PostgreSQL projects only' } } });
    renderPage();
    expect(await screen.findByText('running queries are shown for PostgreSQL projects only')).toBeInTheDocument();
  });
});
