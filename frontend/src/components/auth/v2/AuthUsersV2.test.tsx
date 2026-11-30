import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthUsersV2 } from './AuthUsersV2';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const USERS = {
  users: [
    { id: 1, email: 'alice@test.com', role: 'user', allowedRoles: ['user'] },
    { id: 2, email: 'bob@test.com', role: 'editor', allowedRoles: ['editor'] },
  ],
  total: 2,
};

function renderPage(role = 'admin', listing: unknown = USERS) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/provision/p1') return Promise.resolve({ data: { projectId: 'p1', orgId: 'o1' } });
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'Acme', role }] });
    if (url === '/projects/p1/end-users/') {
      return listing === 'fail' ? Promise.reject({ response: { status: 502, data: { error: 'auth service is down' } } }) : Promise.resolve({ data: listing });
    }
    return Promise.resolve({ data: { features: {} } });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/auth/users']}>
        <Routes><Route path="/project/:projectId/auth/users" element={<AuthUsersV2 />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const listCalls = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/projects/p1/end-users/');

describe('AuthUsersV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test("lists the project's end users from the end-users route, under a heading", async () => {
    renderPage();
    expect(screen.getByRole('heading', { level: 1, name: 'Users' })).toBeInTheDocument();
    expect(await screen.findByText('alice@test.com')).toBeInTheDocument();
    expect(screen.getByText('bob@test.com')).toBeInTheDocument();
    expect(listCalls()).toHaveLength(1);
  });

  test('never calls the project auth routes the server does not serve', async () => {
    renderPage();
    await screen.findByText('alice@test.com');
    const urls = vi.mocked(api.get).mock.calls.map(([url]) => String(url));
    expect(urls.filter((url) => url.includes('/auth/users') || url.includes('/auth/sessions'))).toEqual([]);
  });

  test('search narrows the list by address', async () => {
    renderPage();
    await screen.findByText('alice@test.com');
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search users' }), 'bob');
    expect(screen.queryByText('alice@test.com')).not.toBeInTheDocument();
    expect(screen.getByText('bob@test.com')).toBeInTheDocument();
  });

  test('a list that fails shows the server reason', async () => {
    renderPage('admin', 'fail');
    expect(await screen.findByRole('alert')).toHaveTextContent('auth service is down');
  });

  test.each(['developer', 'viewer'])('a %s is told only admins see end users, and no address is fetched or shown', async (role) => {
    renderPage(role);
    expect(await screen.findByText(/Only project admins and owners/)).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('searchbox')).not.toBeInTheDocument());
    expect(screen.queryByText('alice@test.com')).not.toBeInTheDocument();
    expect(listCalls()).toHaveLength(0);
  });

  test('a role that cannot be read is treated as not admin', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('boom'));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/project/p1/auth/users']}>
          <Routes><Route path="/project/:projectId/auth/users" element={<AuthUsersV2 />} /></Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByText(/Only project admins and owners/)).toBeInTheDocument();
    expect(screen.queryByRole('searchbox')).not.toBeInTheDocument();
  });
});
