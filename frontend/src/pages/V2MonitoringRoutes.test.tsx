import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AdvisorsRoute, AuthSettingsRoute, LogsRoute, MetricsRoute, SlowQueriesRoute } from './V2MonitoringRoutes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));
vi.mock('../components/MetricsEndpointCard', () => ({ MetricsEndpointCard: () => null }));
vi.mock('../components/LogDrainsCard', () => ({ LogDrainsCard: () => null }));

function renderAt(path: string, flag: boolean) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { studio_v2: flag } } };
    if (url.includes('auth-settings')) return { data: { siteUrl: 'https://a.example.com', requireEmailVerification: false } };
    if (url.includes('slow-queries')) return { data: { enabled: true, canReset: false, queries: [] } };
    if (url.endsWith('/logs?lines=50&since=1h')) return { data: { logs: '' } };
    if (url.includes('metrics/current')) return { data: { metricsAvailable: true, cpuUsageCores: 0.25, healthStatus: 'HEALTHY' } };
    if (url.includes('metrics/history')) return { data: { metrics: [] } };
    return { data: [] };
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/project/:projectId/auth/settings" element={<AuthSettingsRoute />} />
          <Route path="/project/:projectId/monitoring/metrics" element={<MetricsRoute />} />
          <Route path="/project/:projectId/monitoring/logs" element={<LogsRoute />} />
          <Route path="/project/:projectId/monitoring/slow-queries" element={<SlowQueriesRoute />} />
          <Route path="/project/:projectId/database/advisors" element={<AdvisorsRoute />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// The v1 metrics page has no title of its own, so it is told apart by having no h1 and its numbers.
const CASES: [string, string, string | null][] = [
  ['/project/p1/auth/settings', 'Auth settings', 'Auth Settings'],
  ['/project/p1/monitoring/metrics', 'Metrics', null],
  ['/project/p1/monitoring/logs', 'Logs', 'Log Explorer'],
  ['/project/p1/monitoring/slow-queries', 'Slow queries', 'Slow queries'],
  ['/project/p1/database/advisors', 'Advisors', 'Database Advisors'],
];

describe('v2 auth settings and monitoring routes', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each(CASES)('%s: the v2 page with the flag on', async (path, heading) => {
    renderAt(path, true);
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeInTheDocument();
  });

  test.each(CASES)('%s: the v1 page with the flag off', async (path, _heading, v1) => {
    renderAt(path, false);
    if (v1) expect(await screen.findByRole('heading', { name: v1 })).toBeInTheDocument();
    else expect(await screen.findByText('0.25 cores')).toBeInTheDocument();
    expect(screen.queryByRole('heading', { level: 1 })).not.toBeInTheDocument();
  });
});
