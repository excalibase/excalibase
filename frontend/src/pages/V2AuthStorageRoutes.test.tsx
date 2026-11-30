import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthSessionsRoute, AuthUsersRoute, StorageRoute } from './V2AuthStorageRoutes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('../components/endusers/EndUserRoles', () => ({ EndUserRoles: () => null }));

function renderAt(path: string, flag: boolean) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: { studio_v2: flag } } });
    return Promise.resolve({ data: [] });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/project/:projectId/auth/users" element={<AuthUsersRoute />} />
          <Route path="/project/:projectId/auth/sessions" element={<AuthSessionsRoute />} />
          <Route path="/project/:projectId/storage" element={<StorageRoute />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('v2 auth and storage routes', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each([
    ['/project/p1/auth/users', 'Users', 'Auth Users'],
    ['/project/p1/auth/sessions', 'Sessions', 'Sessions'],
    ['/project/p1/storage', 'Storage', 'Buckets'],
  ])('%s: v2 page with the flag on', async (path, heading) => {
    renderAt(path, true);
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeInTheDocument();
  });

  test.each([
    ['/project/p1/auth/users', 'Auth Users'],
    ['/project/p1/auth/sessions', 'Sessions'],
    ['/project/p1/storage', 'Buckets'],
  ])('%s: v1 page with the flag off', async (path, v1Heading) => {
    renderAt(path, false);
    expect(await screen.findByRole('heading', { name: v1Heading })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { level: 1 })).not.toBeInTheDocument();
  });
});
