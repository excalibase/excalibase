import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { AdvisorsRoute, AuthSettingsRoute, LogsRoute, SlowQueriesRoute } from './V2MonitoringRoutes';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));
vi.mock('../components/MetricsEndpointCard', () => ({ MetricsEndpointCard: () => null }));
vi.mock('../components/LogDrainsCard', () => ({ LogDrainsCard: () => null }));

function Where() {
  const { pathname, search } = useLocation();
  return <p data-testid="where">{pathname}{search}</p>;
}

function renderAt(path: string, orgRole?: string) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: {} } };
    if (url.includes('auth-settings')) return { data: { siteUrl: 'https://a.example.com', requireEmailVerification: false } };
    if (url.includes('auth-providers')) return { data: { providers: [] } };
    if (url.includes('auth-hooks')) return { data: { secretSet: false, canChange: true, hooks: [] } };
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
          <Route path="/project/:projectId/monitoring/logs" element={<LogsRoute />} />
          <Route path="/project/:projectId/monitoring/slow-queries" element={<SlowQueriesRoute />} />
          <Route path="/project/:projectId" element={<Where />} />
          <Route path="/project/:projectId/database/advisors" element={<AdvisorsRoute />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// The page's own file is loaded before the wait for its heading starts. Loading it (its first compile) is part of
// the test's time, not of findBy's: on a busy machine it alone took longer than one wait.
const CASES: [string, string, () => Promise<unknown>][] = [
  ['/project/p1/auth/settings', 'Auth settings', () => import('../components/auth/v2/AuthSettingsV2')],
  ['/project/p1/monitoring/logs', 'Logs', () => import('../components/monitoring/v2/LogsV2')],
  ['/project/p1/monitoring/slow-queries', 'Slow queries', () => import('../components/monitoring/v2/SlowQueriesV2')],
];

describe('v2 auth settings and monitoring routes', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: 'u1', username: 'root', email: 'r@e.test', role: 'platform_admin' }, isAuthenticated: true });
  });

  test.each(CASES)('%s: the page on the canvas', async (path, heading, load) => {
    await load();
    renderAt(path);
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeInTheDocument();
  });

  test('advisors: the URL leaves for the database panel', async () => {
    renderAt('/project/p1/database/advisors', 'developer');
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?service=database&tab=more&view=advisors');
  });
});
