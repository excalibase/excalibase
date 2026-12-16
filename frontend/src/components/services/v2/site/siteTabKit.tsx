import { render } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { vi } from 'vitest';
import { api } from '../../../../api/client';
import { useAuthStore } from '../../../../stores/auth-store';
import { SitePanel } from '../SitePanel';

export const SITE = { id: 'web', projectId: 'p1', name: 'web', hostname: 'web.excalibase.app', url: 'https://web.excalibase.app', spaFallback: false, kind: 'static', liveDeployId: 'd2' };

export const world = { site: { ...SITE } as Record<string, unknown>, deploys: [] as unknown[], role: 'owner', tokens: [] as unknown[] };

export function route(url: string) {
  const ok = (data: unknown) => Promise.resolve({ data });
  if (url === '/orgs') return ok([{ id: 'org-1', name: 'Acme', role: world.role }]);
  if (url === '/orgs/org-1/my-access') return ok({ actions: {} });
  if (url === '/config') return ok({ deploymentMode: 'cloud', appHosting: true, sites: true, features: { studio_v2: true, sitesserver: true } });
  if (url === '/provision/p1') return ok({ projectId: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', databaseName: 'main', status: 'ACTIVE', tier: 'FREE' });
  if (url.endsWith('/sites/web')) return ok(world.site);
  if (url.endsWith('/sites/web/deploys')) return ok(world.deploys);
  if (url.endsWith('/sites/web/tokens')) return ok(world.tokens);
  if (url.endsWith('/sites/web/domains')) return ok([]);
  return Promise.reject(Object.assign(new Error('not mocked'), { response: { status: 404, data: {} } }));
}

export function renderSite(tab: string) {
  const onTab = vi.fn();
  const onClose = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <SitePanel projectId="p1" siteId="web" tab={tab} onTab={onTab} onClose={onClose} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { onTab, onClose };
}

export function setupSite() {
  vi.clearAllMocks();
  world.site = { ...SITE };
  world.deploys = [];
  world.role = 'owner';
  world.tokens = [];
  useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'user' } } as never);
  vi.mocked(api.get).mockImplementation(route as never);
  vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
}
