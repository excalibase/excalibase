import type { ReactNode } from 'react';
import { render } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { vi } from 'vitest';
import { api } from '../../../../api/client';
import { useAuthStore } from '../../../../stores/auth-store';
import { StoragePanel } from '../StoragePanel';

export const BUCKET = { id: 'b1', projectId: 'p1', name: 'avatars', public: false, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z' };
export const obj = (key: string, size = 2048) => ({ id: key, bucketId: 'b1', key, size, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' });

export const world = {
  buckets: [BUCKET] as unknown[], objects: [] as unknown[], role: 'owner', s3: true,
  keys: [] as unknown[], missing: false,
};

export function route(url: string) {
  const ok = (data: unknown) => Promise.resolve({ data });
  if (url === '/orgs') return ok([{ id: 'org-1', name: 'Acme', role: world.role }]);
  if (url === '/orgs/org-1/my-access') return ok({ actions: {} });
  if (url === '/config') return ok({ deploymentMode: 'cloud', appHosting: true, features: { studio_v2: true, s3: world.s3 } });
  if (url === '/provision/p1') return ok({ projectId: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', status: 'ACTIVE', tier: 'FREE' });
  if (url === '/projects/p1/storage/buckets') return ok(world.buckets);
  if (url === '/projects/p1/storage/buckets/avatars/objects') return ok({ objects: world.objects });
  if (url === '/projects/p1/storage/s3-keys') return ok({ keys: world.keys, endpoint: 'https://s3.example.test', region: 'auto' });
  if (url.startsWith('/projects/p1/storage/buckets/avatars/download-url/')) return ok({ url: 'https://files.example.test/x', public: false });
  return Promise.reject(Object.assign(new Error('not mocked'), { response: { status: 404, data: {} } }));
}

export function renderStorage(tab: string) {
  const onTab = vi.fn();
  const onClose = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <StoragePanel projectId="p1" bucketName="avatars" tab={tab} onTab={onTab} onClose={onClose} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { onTab, onClose };
}

export function setupStorage() {
  vi.clearAllMocks();
  world.buckets = [BUCKET];
  world.objects = [];
  world.role = 'owner';
  world.s3 = true;
  world.keys = [];
  useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'user' } } as never);
  vi.mocked(api.get).mockImplementation(route as never);
  vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
}

// A part of a panel on its own, with the providers it needs.
export function renderNode(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>{node}</MemoryRouter>
    </QueryClientProvider>,
  );
}
