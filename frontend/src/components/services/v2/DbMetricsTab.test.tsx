import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { DbMetricsTab } from './DbMetricsTab';
import { calledWith, database, plane, renderTab, resetPlane, settle } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const CURRENT = {
  metricsAvailable: true,
  unavailableReason: null,
  healthStatus: 'HEALTHY',
  cpuUsageCores: 0.25,
  cpuLimitCores: 2,
  instanceCount: 2,
  memoryUsageMB: 512,
  memoryLimitMB: 2048,
  storageLimit: '10Gi',
  databaseSizeBytes: 2048,
  activeConnections: 3,
  maxConnections: 50,
  lastBackupTime: '2026-10-02T03:00:00Z',
  pods: [
    { name: 'db-1', role: 'primary', cpuCores: 0.2, cpuLimitCores: 1, memoryMB: 300, memoryLimitMB: 1024 },
    { name: 'db-2', role: 'replica', cpuCores: 0.05, cpuLimitCores: 1, memoryMB: 212, memoryLimitMB: 1024 },
  ],
};
const HISTORY = {
  metrics: [
    { metricsAvailable: true, timestamp: '2026-10-02T01:00:00Z', cpuUsagePercent: 10, memoryUsagePercent: 20, diskUsagePercent: 5, activeConnections: 2 },
    { metricsAvailable: true, timestamp: '2026-10-02T01:01:00Z', cpuUsagePercent: 30, memoryUsagePercent: 25, diskUsagePercent: 6, activeConnections: 3 },
  ],
};

function open(current: unknown = CURRENT, history: unknown = HISTORY) {
  plane.routes['/provision/p1/metrics/current'] = current;
  plane.routes['/provision/p1/metrics/history*'] = history;
  plane.routes['/provision/p1'] = database();
  plane.routes['/projects/p1/metrics-keys'] = [];
  return renderTab(<DbMetricsTab project={database()} />, '/project/p1');
}

beforeEach(resetPlane);

describe('metrics tab', () => {
  test('reads usage against the limits', async () => {
    open();
    expect(await screen.findByText('0.25 cores')).toBeInTheDocument();
    expect(screen.getByText('/ 2 limit (2 instances)')).toBeInTheDocument();
    expect(screen.getByText('512 MB')).toBeInTheDocument();
    expect(screen.getByText('3 of 50')).toBeInTheDocument();
    expect(screen.getByText('Healthy')).toBeInTheDocument();
    expect(screen.getByText('10Gi')).toBeInTheDocument();
  });

  test('lists each instance with its role and use', async () => {
    open();
    const primary = await screen.findByTestId('instance-db-1');
    expect(within(primary).getByText('primary')).toBeInTheDocument();
    expect(primary).toHaveTextContent('Memory 300 / 1024 MB');
    expect(screen.getByTestId('instance-db-2')).toHaveTextContent('replica');
  });

  test('draws CPU, memory, storage and connections once there is history, each with its value and limit', async () => {
    open();
    for (const title of ['CPU', 'Memory', 'Storage', 'Connections']) {
      expect(await screen.findByRole('img', { name: `${title} over time` })).toBeInTheDocument();
    }
    expect(within(screen.getByTestId('chart-cpu')).getByText('/ 2 limit (2 instances)')).toBeInTheDocument();
    expect(within(screen.getByTestId('chart-connections')).getByText('3 of 50')).toBeInTheDocument();
    expect(within(screen.getByTestId('chart-memory')).getByText('512 MB')).toBeInTheDocument();
  });

  // EXC-1144: a database out of free connections cannot be asked; the page must not say "0 of —".
  test('connections that could not be read say Unavailable with the reason, never 0', async () => {
    const reason = 'The database did not answer how many connections are in use. It may be out of free connections.';
    open({ ...CURRENT, activeConnections: null, maxConnections: null, connectionsUnavailableReason: reason });
    await screen.findByText('0.25 cores');
    const chart = screen.getByTestId('chart-connections');
    expect(within(chart).getByText('Unavailable')).toBeInTheDocument();
    expect(within(chart).getByText(reason)).toBeInTheDocument();
    expect(chart).not.toHaveTextContent('0 of');
  });

  test('connections that are null without a reason keep the plain Not available', async () => {
    open({ ...CURRENT, activeConnections: null, maxConnections: null });
    await screen.findByText('0.25 cores');
    expect(within(screen.getByTestId('chart-connections')).getByText('Not available')).toBeInTheDocument();
  });

  test('a new project with no history draws no charts', async () => {
    open(CURRENT, { metrics: null });
    await screen.findByText('0.25 cores');
    await settle();
    expect(screen.queryByRole('img', { name: /over time/ })).not.toBeInTheDocument();
    expect(within(screen.getByTestId('chart-cpu')).getByText(/Not enough readings yet/)).toBeInTheDocument();
  });

  test('a flat zero history draws no charts', async () => {
    open(CURRENT, { metrics: HISTORY.metrics.map((m) => ({ ...m, cpuUsagePercent: 0, memoryUsagePercent: 0 })) });
    await screen.findByText('0.25 cores');
    await settle();
    expect(screen.queryByRole('img', { name: /over time/ })).not.toBeInTheDocument();
  });

  test('Resources is open first; Performance lists the slow statements and links to the SQL editor', async () => {
    plane.routes['/provision/p1/slow-queries*'] = { enabled: true, canReset: true, canEnable: true, engine: 'postgres', queries: [{ query: 'select * from orders', calls: 12, totalTimeMs: 900, meanTimeMs: 75, rows: 40 }] };
    open();
    expect(await screen.findByRole('button', { name: 'Resources' })).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByRole('link', { name: 'Alerts' })).toHaveAttribute('href', '/project/p1/monitoring/alerts');
    await userEvent.click(screen.getByRole('button', { name: 'Performance' }));
    expect(await screen.findByText('select * from orders')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Resources' })).toHaveAttribute('aria-pressed', 'false');
    expect(screen.queryByTestId('chart-cpu')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: /SQL editor/ })).toHaveAttribute('href', expect.stringContaining('view=sql'));
  });

  test('an unmeasured value says so', async () => {
    open({ ...CURRENT, cpuUsageCores: null, memoryUsageMB: null, lastBackupTime: undefined, pods: undefined });
    expect(await screen.findAllByText('Not available')).toHaveLength(2);
    expect(screen.getByText('None')).toBeInTheDocument();
    expect(screen.queryByTestId('instance-db-1')).not.toBeInTheDocument();
  });

  test('metrics that cannot be read say why, without setup instructions', async () => {
    open({ metricsAvailable: false, unavailableReason: 'The database is not reachable' });
    expect(await screen.findByText('The database is not reachable.')).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Metrics unavailable' })).toBeInTheDocument();
    expect(screen.queryByText(/9187|metricsEnabled/)).not.toBeInTheDocument();
  });

  test('a single host with monitoring off says metrics are not on, as a plain sentence and with no Kubernetes', async () => {
    open({ metricsAvailable: false, unavailableReason: 'database metrics are not turned on for this single host: switch on host monitoring to see them' });
    const note = await screen.findByText(/^Database metrics are not turned on for this single host/);
    expect(note).toHaveTextContent(/to see them\.$/);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(note.textContent).not.toMatch(/kubernetes/i);
  });

  test('a project that has no metrics yet says so', async () => {
    plane.routes['/provision/p1/metrics/current'] = null;
    renderTab(<DbMetricsTab project={database()} />);
    expect(await screen.findByText('No metrics yet.')).toBeInTheDocument();
  });

  test('the container section stays off off a single host, and the endpoint card is there', async () => {
    open();
    await screen.findByText('0.25 cores');
    await settle();
    expect(calledWith('/containers/metrics')).toBe(false);
    expect(calledWith('/metrics-keys')).toBe(true);
  });

  test('the container section appears on a single host', async () => {
    plane.features = { hostmetrics: true };
    open();
    await screen.findByText('0.25 cores');
    await settle();
    expect(calledWith('/containers/metrics')).toBe(true);
    expect(calledWith('/metrics-keys')).toBe(true);
  });
});
