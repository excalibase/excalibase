import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { toast } from 'sonner';
import { PerformanceV2 } from './PerformanceV2';
import { RequestsV2 } from './RequestsV2';
import { AlertsV2 } from './AlertsV2';
import { api } from '../../../../api/client';
import { plane, renderTab, resetPlane } from '../../../services/v2/dbTabTestKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const PERF = '/provision/p1/performance';
const summary = { available: true, cacheHitRatio: 99.4, activeConnections: 3, maxConnections: 60, databaseSize: '48 MB', slowQueryCount: 2, avgQueryTimeMs: 12.5 };

beforeEach(() => {
  resetPlane();
  plane.routes[`${PERF}/summary`] = summary;
  plane.routes[`${PERF}/top-queries?limit=15`] = [{ query: 'select * from orders', calls: 1200, totalExecTimeMs: 5000, avgExecTimeMs: 4.2, rows: 99 }];
  plane.routes[`${PERF}/wait-events`] = [{ waitEventType: 'Lock', waitEvent: 'relation', count: 4 }];
});

describe('Performance page', () => {
  test('one h1; the overview cards, then Top queries and Wait events as tabs', async () => {
    renderTab(<PerformanceV2 />, '/project/p1');
    expect(await screen.findByRole('heading', { level: 1, name: 'Performance' })).toBeInTheDocument();
    expect(await screen.findByText('99.4%')).toBeInTheDocument();
    expect(screen.getByText('3 of 60')).toBeInTheDocument();
    expect(screen.getByText('48 MB')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('tab', { name: 'Top queries' }));
    expect(await screen.findByText('select * from orders')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('tab', { name: 'Wait events' }));
    expect(await screen.findByText('relation')).toBeInTheDocument();
  });

  test('a failed overview says why, without hiding the other tabs', async () => {
    plane.failing.add(`${PERF}/summary`);
    renderTab(<PerformanceV2 />, '/project/p1');
    expect(await screen.findByText('Performance data unavailable')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Top queries' })).toBeInTheDocument();
  });

  // The server's real answer to the enable call: 202 Accepted with no body.
  test('without pg_stat_statements the page offers to enable it, through the slow-queries route', async () => {
    plane.routes[`${PERF}/summary`] = { available: false };
    vi.mocked(api.post).mockResolvedValue({ status: 202, data: '' } as never);
    renderTab(<PerformanceV2 />, '/project/p1');
    expect(await screen.findByText('Performance Insights not enabled')).toBeInTheDocument();
    expect(screen.getByText(/restarts once to load pg_stat_statements/)).toBeInTheDocument();
    plane.routes[`${PERF}/summary`] = summary;
    await userEvent.click(screen.getByRole('button', { name: 'Enable pg_stat_statements' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/slow-queries/enable'));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith(
      'Accepted. The database restarts once to load pg_stat_statements, which takes about a minute; connections drop meanwhile.',
    ));
    // The page reads the figures again instead of staying on "not enabled".
    expect(await screen.findByText('99.4%')).toBeInTheDocument();
  });

  test('a refused enable is a toast with the reason', async () => {
    plane.routes[`${PERF}/summary`] = { available: false };
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'Not allowed' } } });
    renderTab(<PerformanceV2 />, '/project/p1');
    await userEvent.click(await screen.findByRole('button', { name: 'Enable pg_stat_statements' }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith('Not allowed'));
  });
});

describe('Requests page', () => {
  const totals = [{ timestamp: '2026-10-25T09:00:00Z', family: 'graphql', requests: 1200, clientErrors: 12, serverErrors: 0, p50Ms: 8.2, p95Ms: 140, connections: 0, connectionsOpened: 0, messages: 0 }];
  const body = { projectId: 'p1', range: '1h', from: '2026-10-25T09:00:00Z', to: '2026-10-25T10:00:00Z', stepSeconds: 60, points: [], totals };

  test('one h1, the summary per surface, and a range that asks the server again', async () => {
    plane.routes['/provision/p1/requests*'] = body;
    renderTab(<RequestsV2 />, '/project/p1');
    expect(await screen.findByRole('heading', { level: 1, name: 'Requests' })).toBeInTheDocument();
    expect(await screen.findByText('1,200')).toBeInTheDocument();
    expect(screen.getByText('140 ms')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: '7d' }));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/provision/p1/requests?range=7d'));
  });

  test('a failed read is an error with a retry', async () => {
    renderTab(<RequestsV2 />, '/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent('Request metrics could not be loaded');
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  });
});

describe('Alerts page', () => {
  test('one h1 and each alert with severity, metric, message and state', async () => {
    plane.routes['/alerts/project/p1'] = [
      { id: 'a1', projectId: 'p1', severity: 'CRITICAL', message: 'Disk almost full', metric: 'disk_usage', timestamp: '2026-10-25T09:00:00Z', resolved: false },
      { id: 'a2', projectId: 'p1', severity: 'WARNING', message: 'CPU high', metric: 'cpu_usage', timestamp: null, resolved: true },
    ];
    renderTab(<AlertsV2 />, '/project/p1');
    expect(await screen.findByRole('heading', { level: 1, name: 'Alerts' })).toBeInTheDocument();
    expect(await screen.findByText('Disk almost full')).toBeInTheDocument();
    expect(screen.getByText('disk usage')).toBeInTheDocument();
    expect(screen.getByText('Firing')).toBeInTheDocument();
    expect(screen.getByText('Resolved')).toBeInTheDocument();
  });

  test('says there are none only after the list loaded', async () => {
    plane.routes['/alerts/project/p1'] = [];
    renderTab(<AlertsV2 />, '/project/p1');
    expect(await screen.findByText('No alerts.')).toBeInTheDocument();
  });

  test('a failed list says why and can be retried', async () => {
    plane.failing.add('/alerts/project/p1');
    renderTab(<AlertsV2 />, '/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  });
});
