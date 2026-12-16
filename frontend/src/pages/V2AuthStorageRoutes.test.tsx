import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthUsersRoute, StorageRoute } from './V2AuthStorageRoutes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('../components/endusers/EndUserRoles', () => ({ EndUserRoles: () => null }));

function renderAt(path: string) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } });
    return Promise.resolve({ data: [] });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/project/:projectId/auth/users" element={<AuthUsersRoute />} />
          <Route path="/project/:projectId/storage" element={<StorageRoute />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('v2 auth and storage routes', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each([
    ['/project/p1/auth/users', 'Users'],
    ['/project/p1/storage', 'Storage'],
  ])('%s: the page on the canvas', async (path, heading) => {
    renderAt(path);
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeInTheDocument();
  });
});
