import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthUsersPage } from './AuthUsersPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

function renderPage(role: string) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/provision/p1') return Promise.resolve({ data: { projectId: 'p1', orgId: 'o1' } });
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'Acme', role }] });
    if (url === '/projects/p1/end-users/') return Promise.resolve({ data: { users: [{ id: 1, email: 'alice@test.com', role: 'user', allowedRoles: ['user'] }], total: 1 } });
    return Promise.resolve({ data: { features: {} } });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/auth/users']}>
        <Routes><Route path="/project/:projectId/auth/users" element={<AuthUsersPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('AuthUsersPage', () => {
  beforeEach(() => vi.clearAllMocks());

  test("lists the project's end users from the end-users route and calls no other users route", async () => {
    renderPage('admin');
    expect(await screen.findByText('alice@test.com')).toBeInTheDocument();
    const urls = vi.mocked(api.get).mock.calls.map(([url]) => String(url));
    expect(urls).toContain('/projects/p1/end-users/');
    expect(urls.filter((url) => url.includes('/auth/users') || url.includes('/auth/sessions'))).toEqual([]);
  });

  test('a developer sees the admin-only note and no address', async () => {
    renderPage('developer');
    expect(await screen.findByText(/Only project admins and owners/)).toBeInTheDocument();
    expect(screen.queryByText('alice@test.com')).not.toBeInTheDocument();
  });
});
