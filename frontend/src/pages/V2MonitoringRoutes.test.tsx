import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AdvisorsRoute, AuthSettingsRoute, LogsRoute, MetricsRoute, SlowQueriesRoute } from './V2MonitoringRoutes';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));
vi.mock('../components/MetricsEndpointCard', () => ({ MetricsEndpointCard: () => null }));
vi.mock('../components/LogDrainsCard', () => ({ LogDrainsCard: () => null }));

function renderAt(path: string, flag: boolean, orgRole?: string) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { studio_v2: flag } } };
    if (url.includes('auth-settings')) return { data: { siteUrl: 'https://a.example.com', requireEmailVerification: false } };
    if (url.includes('slow-queries')) return { data: { enabled: true, canReset: false, queries: [] } };
    if (url.endsWith('/logs?lines=50&since=1h')) return { data: { logs: '' } };
    if (url.includes('metrics/current')) return { data: { metricsAvailable: true, cpuUsageCores: 0.25, healthStatus: 'HEALTHY' } };
    if (url.includes('metrics/history')) return { data: { metrics: [] } };
    if (url === '/provision/p1') return { data: { id: 'p1', orgId: 'o1' } };
    if (url.includes('orgs') && orgRole) return { data: [{ id: 'o1', name: 'Org', role: orgRole }] };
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
  ['/project/p1/database/advisors', 'Advisors', 'Advisors'],
];

describe('v2 auth settings and monitoring routes', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: 'u1', username: 'root', email: 'r@e.test', role: 'platform_admin' }, isAuthenticated: true });
  });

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

  // The advisors read names permission rules: the server asks for a Developer (EXC-902).
  test.each([[false], [true]])('advisors are not offered to a Viewer (studio v2 %s)', async (flag) => {
    useAuthStore.setState({ user: { id: 'u2', username: 'dev', email: 'd@e.test', role: 'user' }, isAuthenticated: true });
    renderAt('/project/p1/database/advisors', flag, 'viewer');
    expect(await screen.findByText(/Advisors are for Developers and above/)).toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('/advisors'))).toBe(false);
  });

  test('advisors open for a Developer', async () => {
    useAuthStore.setState({ user: { id: 'u2', username: 'dev', email: 'd@e.test', role: 'user' }, isAuthenticated: true });
    renderAt('/project/p1/database/advisors', true, 'developer');
    expect(await screen.findByRole('heading', { level: 1, name: 'Advisors' })).toBeInTheDocument();
    expect(screen.queryByText(/Advisors are for Developers and above/)).not.toBeInTheDocument();
  });
});
