import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { ReactElement } from 'react';
import { MetricsV2 } from './MetricsV2';
import { LogsV2 } from './LogsV2';
import { SlowQueriesV2 } from './SlowQueriesV2';
import { AdvisorsV2 } from './AdvisorsV2';
import { AuthSettingsV2 } from '../../auth/v2/AuthSettingsV2';
import { AuthSettingsPage } from '../../../pages/AuthSettingsPage';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const ALL_AUTH = { authoauth: true, authotp: true, authguest: true, authhooks: true, authmfa: true, advisors: true, hostmetrics: true, logdrains: true, metricsendpoint: true };
const POD = { name: 'db-1', role: 'primary', cpuCores: 0.1, cpuLimitCores: 1, memoryMB: 100, memoryLimitMB: 1024 };
const BODIES: Record<string, unknown> = {
  '/provision/p1/metrics/current': { metricsAvailable: true, cpuUsageCores: 0.2, healthStatus: 'HEALTHY', instanceCount: 1, pods: [POD] },
  '/provision/p1/metrics/history': { metrics: [] },
  '/provision/p1/logs': { logs: 'INFO started\n' },
  '/provision/p1/slow-queries': { enabled: false, canEnable: true, engine: 'postgres', queries: [] },
  '/provision/p1/advisors': {
    engine: 'postgres',
    findings: [{ check: 'unused_index', category: 'security', level: 'warning', object: 'a.b', message: 'm', fixHint: 'h' }],
    checks: [],
  },
  '/projects/p1/auth-hooks': { secretSet: true, canChange: true, hooks: [{ hook: 'send_email', enabled: false, host: 'mail.example.com', url: 'https://mail.example.com/x' }] },
  '/projects/p1/auth-providers': { providers: [{ provider: 'google', enabled: false, clientId: '', clientSecretSet: false, callbackUrl: 'https://cb.example.com' }] },
  '/projects/p1/containers/metrics': { containers: [] },
  '/projects/p1/log-drains': [],
  '/projects/p1/metrics-keys': [],
  '/projects/p1/auth-settings': { siteUrl: 'https://a.example.com', requireEmailVerification: false },
};

function renderAt(element: ReactElement) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: ALL_AUTH } };
    if (url === '/provision/p1') return { data: { projectId: 'p1', orgId: 'o1' } };
    if (url === '/orgs') return { data: [{ id: 'o1', name: 'Acme', role: 'admin' }] };
    const hit = Object.entries(BODIES).find(([prefix]) => url.startsWith(prefix));
    return { data: hit ? hit[1] : [] };
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/x']}>
        <Routes><Route path="/project/:projectId/x" element={element} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const levels = () => screen.getAllByRole('heading').map((heading) => Number(heading.tagName.slice(1)));

// The page's outline: it starts at h1 and never drops more than one level at a time.
function expectNoSkippedLevels() {
  const found = levels();
  expect(found[0]).toBe(1);
  found.forEach((level, at) => {
    if (at > 0) expect(level, `heading ${at + 1} of ${found.join(',')}`).toBeLessThanOrEqual(found[at - 1] + 1);
  });
}

describe('v2 heading levels', () => {
  beforeEach(() => vi.clearAllMocks());

  test('metrics: h1, then its sections', async () => {
    renderAt(<MetricsV2 />);
    await screen.findByRole('heading', { name: 'Resources' });
    await screen.findByRole('heading', { name: 'Prometheus endpoint' });
    expect((await screen.findByRole('heading', { name: 'Containers' })).tagName).toBe('H2');
    expectNoSkippedLevels();
    expect(screen.getByRole('heading', { name: 'Resources' }).tagName).toBe('H2');
  });

  test('logs: h1, then the log drains', async () => {
    renderAt(<LogsV2 />);
    await screen.findByText('INFO started');
    await screen.findByRole('heading', { name: /Log forwarding/ });
    expectNoSkippedLevels();
  });

  test('slow queries: h1, then the statistics-off notice', async () => {
    renderAt(<SlowQueriesV2 />);
    expect((await screen.findByRole('heading', { name: /Query statistics are off/ })).tagName).toBe('H2');
    expectNoSkippedLevels();
  });

  test('advisors: h1, then each finding', async () => {
    renderAt(<AdvisorsV2 />);
    expect((await screen.findByRole('heading', { name: 'Unused index' })).tagName).toBe('H2');
    expectNoSkippedLevels();
  });

  test('auth settings: h1, then every card at h2 and what is inside them at h3', async () => {
    renderAt(<AuthSettingsV2 />);
    for (const name of ['Multi-factor authentication', 'Redirect URLs', 'Auth hooks', 'Email sign-in', 'Guest sign-in', 'Sign-in providers']) {
      expect((await screen.findByRole('heading', { name })).tagName).toBe('H2');
    }
    expect((await screen.findByRole('heading', { name: /Google/ })).tagName).toBe('H3');
    expectNoSkippedLevels();
  });

  test('v1 keeps its own levels', async () => {
    renderAt(<AuthSettingsPage />);
    expect((await screen.findByRole('heading', { name: 'Multi-factor authentication' })).tagName).toBe('H4');
    expect(within(document.body).getByRole('heading', { name: 'Auth hooks' }).tagName).toBe('H4');
  });
});
