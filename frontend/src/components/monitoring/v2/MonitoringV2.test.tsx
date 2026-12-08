import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, fireEvent } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { ReactElement } from 'react';
import { MetricsV2 } from './MetricsV2';
import { LogsV2 } from './LogsV2';
import { SlowQueriesV2 } from './SlowQueriesV2';
import { AdvisorsV2 } from './AdvisorsV2';
import { ADVISORS_NOTE } from '../../advisors/ProjectAdvisors';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('../../../hooks/useProjectRole', () => ({ useProjectRole: () => ({ role: 'developer', canDevelop: true, canAdmin: false, isLoading: false, failed: false }) }));
vi.mock('../ProjectContainersSection', () => ({ ProjectContainersSection: () => <p>containers section</p> }));
vi.mock('../../MetricsEndpointCard', () => ({ MetricsEndpointCard: () => <p>metrics endpoint</p> }));
vi.mock('../../LogDrainsCard', () => ({ LogDrainsCard: () => <p>log drains</p> }));

const CURRENT = { metricsAvailable: true, cpuUsageCores: 0.25, cpuLimitCores: 1, memoryUsageMB: 300, memoryLimitMB: 1024, activeConnections: 4, maxConnections: 100, healthStatus: 'HEALTHY', instanceCount: 1 };
const SLOW = { enabled: true, canReset: true, canEnable: true, engine: 'postgres', queries: [{ query: 'select * from orders', calls: 12, totalTimeMs: 900, meanTimeMs: 75, rows: 40 }] };
const PROJECT_REPORT = {
  engine: 'postgres',
  findings: [{ check: 'unused_index', category: 'performance', level: 'warning', object: 'app.items', index: 'items_a', message: 'Index items_a is never used.', fixHint: 'Drop it.', fixSql: 'DROP INDEX items_a;' }],
  checks: [{ id: 'fk_without_index', category: 'performance', status: 'unavailable', reason: 'no access' }],
};

function serve(routes: Record<string, unknown>, features: Record<string, boolean> = {}) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features } };
    const hit = Object.entries(routes).find(([prefix]) => url.startsWith(prefix));
    if (!hit) return { data: [] };
    if (hit[1] instanceof Error) throw { response: { status: 500, data: { error: hit[1].message } } };
    return { data: hit[1] };
  }) as never);
}

function renderAt(element: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/x']}>
        <Routes><Route path="/project/:projectId/x" element={element} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const h1 = (name: string) => screen.getByRole('heading', { level: 1, name });

describe('MetricsV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('heading, the current numbers and the metrics endpoint', async () => {
    serve({ '/provision/p1/metrics/current': CURRENT, '/provision/p1/metrics/history': { metrics: [] } });
    renderAt(<MetricsV2 />);
    expect(h1('Metrics')).toBeInTheDocument();
    expect(await screen.findByText('0.25 cores')).toBeInTheDocument();
    expect(screen.getByText('300 MB')).toBeInTheDocument();
    expect(screen.getByText('metrics endpoint')).toBeInTheDocument();
  });

  test('says why when metrics are unavailable', async () => {
    serve({ '/provision/p1/metrics/current': { metricsAvailable: false, unavailableReason: 'exporter is not running' }, '/provision/p1/metrics/history': { metrics: [] } });
    renderAt(<MetricsV2 />);
    expect(await screen.findByText('exporter is not running')).toBeInTheDocument();
  });

  test('shows the containers section only with the host metrics feature', async () => {
    serve({ '/provision/p1/metrics/current': CURRENT, '/provision/p1/metrics/history': { metrics: [] } }, { hostmetrics: true });
    renderAt(<MetricsV2 />);
    expect(await screen.findByText('containers section')).toBeInTheDocument();
  });
});

describe('LogsV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('heading, coloured lines, the search and the range', async () => {
    serve({ '/provision/p1/logs': { logs: 'INFO started\nERROR boom\n' } });
    renderAt(<LogsV2 />);
    expect(h1('Logs')).toBeInTheDocument();
    expect(await screen.findByText('ERROR boom')).toHaveClass('min-w-0');
    expect(screen.getByText('ERROR boom').parentElement).toHaveClass('text-red-400');
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search logs' }), { target: { value: 'zzz' } });
    expect(await screen.findByTestId('log-filtered-out')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: '24h' }));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/provision/p1/logs?lines=500&since=24h', expect.anything()));
    expect(screen.getByText('log drains')).toBeInTheDocument();
  });

  test('a failed load shows the server reason', async () => {
    serve({ '/provision/p1/logs': new Error('loki is down') });
    renderAt(<LogsV2 />);
    expect(await screen.findByTestId('log-source-database')).toHaveTextContent('loki is down');
  });
});

describe('SlowQueriesV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('heading, the statements, sort and reset behind a confirm', async () => {
    serve({ '/provision/p1/slow-queries': SLOW });
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    renderAt(<SlowQueriesV2 />);
    expect(h1('Slow queries')).toBeInTheDocument();
    expect(await screen.findByText('select * from orders')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Mean time' }));
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('sort=mean'))).toBe(true));
    await userEvent.click(screen.getByRole('button', { name: /Reset statistics/ }));
    expect(api.post).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/slow-queries/reset'));
  });

  test('a member who cannot reset is not offered it', async () => {
    serve({ '/provision/p1/slow-queries': { ...SLOW, canReset: false } });
    renderAt(<SlowQueriesV2 />);
    await screen.findByText('select * from orders');
    expect(screen.queryByRole('button', { name: /Reset statistics/ })).not.toBeInTheDocument();
  });

  test('when statistics are off an admin can turn them on after confirming', async () => {
    serve({ '/provision/p1/slow-queries': { ...SLOW, enabled: false, queries: [] } });
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    renderAt(<SlowQueriesV2 />);
    await userEvent.click(await screen.findByRole('button', { name: 'Turn on query statistics' }));
    await userEvent.click(screen.getByRole('button', { name: 'Turn on' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/slow-queries/enable'));
  });
});

describe('AdvisorsV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('with the advisors feature: heading, findings per tab, skipped checks, re-run', async () => {
    serve({ '/provision/p1/advisors': PROJECT_REPORT }, { advisors: true });
    renderAt(<AdvisorsV2 />);
    expect(h1('Advisors')).toBeInTheDocument();
    await userEvent.click(await screen.findByTestId('tab-performance'));
    expect(await screen.findByText('Index items_a is never used.')).toBeInTheDocument();
    expect(screen.getByTestId('advisor-fix-sql')).toHaveTextContent('DROP INDEX items_a;');
    expect(screen.getByTestId('advisor-check-fk_without_index')).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('rescan-btn'));
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([u]) => u === '/provision/p1/advisors').length).toBeGreaterThan(1));
  });

  test('says what the page is for once, with the feature on or off', async () => {
    serve({ '/provision/p1/advisors': PROJECT_REPORT }, { advisors: true });
    const { unmount } = renderAt(<AdvisorsV2 />);
    await screen.findByTestId('tab-performance');
    expect(screen.getAllByText(ADVISORS_NOTE)).toHaveLength(1);
    unmount();
    serve({ '/schema/p1/advisors/performance': [], '/schema/p1/advisors/security': [] });
    renderAt(<AdvisorsV2 />);
    await screen.findByText(/No performance findings/);
    expect(screen.getAllByText(ADVISORS_NOTE)).toHaveLength(1);
  });

  test('without the feature: the schema advisor, performance and security', async () => {
    serve({
      '/schema/p1/advisors/performance': [{ ruleId: 'perf-1', severity: 'high', title: 'Missing index', description: 'd', fix: 'CREATE INDEX x;' }],
      '/schema/p1/advisors/security': [],
    });
    renderAt(<AdvisorsV2 />);
    expect(h1('Advisors')).toBeInTheDocument();
    expect(await screen.findByText('Missing index')).toBeInTheDocument();
    await userEvent.click(screen.getByTestId('tab-security'));
    expect(await screen.findByText(/No security findings/)).toBeInTheDocument();
  });
});
