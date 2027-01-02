import type { ReactNode } from 'react';
import { render } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { vi } from 'vitest';
import { api } from '../../../../api/client';
import { useAuthStore } from '../../../../stores/auth-store';
import { AppPanel } from '../AppPanel';
import { useVariableDrafts } from './variableDrafts';

export const APP = {
  id: 'api', projectId: 'p1', name: 'api', image: 'ghcr.io/me/api:1', env: [] as unknown[], port: 8080, replicas: 1, tier: 'FREE',
  status: 'ACTIVE', version: 3, url: 'https://api.example.app', internalPorts: [] as unknown[],
};

export const world = { app: { ...APP } as Record<string, unknown>, deploys: [] as unknown[], role: 'owner', shared: { projectId: 'p1', valuesVisible: true, canChange: true, max: 20, variables: [] as unknown[] }, registries: [] as string[], gone: false };

export function resetWorld() {
  world.app = { ...APP };
  world.deploys = [];
  world.role = 'owner';
  world.shared = { projectId: 'p1', valuesVisible: true, canChange: true, max: 20, variables: [] };
  world.registries = [];
  world.gone = false;
}

export function route(url: string) {
  const ok = (data: unknown) => Promise.resolve({ data });
  if (url === '/orgs') return ok([{ id: 'org-1', name: 'Acme', role: world.role }]);
  if (url === '/orgs/org-1/my-access') return ok({ actions: {} });
  if (url === '/config') return ok({ deploymentMode: 'cloud', appHosting: true, sites: true, features: {} });
  if (url === '/provision/p1') return ok({ projectId: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', databaseName: 'main', status: 'ACTIVE', tier: 'FREE' });
  if (url.endsWith('/apps/api') && world.gone) return Promise.reject({ response: { status: 404, data: {} } });
  if (url.endsWith('/apps/api')) return ok(world.app);
  if (url.includes('/apps/api/deploys')) return ok(world.deploys);
  if (url.endsWith('/shared-variables/')) return ok(world.shared);
  if (url.endsWith('/registry-credentials/')) return ok(world.registries.map((registry) => ({ registry })));
  if (url.endsWith('/apps/api/domains/')) return ok([]);
  return Promise.reject(Object.assign(new Error('not mocked'), { response: { status: 404, data: {} } }));
}

export function renderApp(tab: string) {
  const onTab = vi.fn();
  const onClose = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <AppPanel projectId="p1" appId="api" tab={tab} onTab={onTab} onClose={onClose} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { onTab, onClose };
}

export function setupApi() {
  vi.clearAllMocks();
  useVariableDrafts.setState({ typed: {} });
  resetWorld();
  useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'user' } } as never);
  vi.mocked(api.get).mockImplementation(route as never);
  vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: { id: 'api', status: 'DELETING', acceptedAt: '2026-10-01T00:00:00Z' } } as never);
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.patch).mockImplementation((_url, body) => Promise.resolve({ data: { ...world.app, ...(body as object) } }) as never);
}

// A part of a panel on its own, with the providers it needs. rerender keeps them.
export function renderNode(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}><MemoryRouter>{children}</MemoryRouter></QueryClientProvider>
  );
  return render(node, { wrapper });
}
