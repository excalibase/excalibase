import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthUsersV2 } from './AuthUsersV2';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));
vi.mock('../../endusers/EndUserRoles', () => ({ EndUserRoles: () => <div data-testid="end-user-roles" /> }));

const USERS = [
  { id: 1, email: 'alice@test.com', full_name: 'Alice A', role: 'user', enabled: true, created_at: '2026-10-01T00:00:00Z', updated_at: '2026-10-01T00:00:00Z', last_login_at: '2026-11-01T00:00:00Z' },
  { id: 2, email: 'bob@test.com', full_name: 'Bob B', role: 'admin', enabled: false, created_at: '2026-10-02T00:00:00Z', updated_at: '2026-10-02T00:00:00Z', last_login_at: null },
];

function renderPage(role = 'admin', users: unknown = USERS) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/provision/p1') return Promise.resolve({ data: { projectId: 'p1', orgId: 'o1' } });
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'Acme', role }] });
    if (url === '/projects/p1/auth/users') {
      return users === 'fail' ? Promise.reject({ response: { status: 502, data: { error: 'auth service is down' } } }) : Promise.resolve({ data: users });
    }
    return Promise.resolve({ data: [] });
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

describe('AuthUsersV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists users under a heading, with a labelled search', async () => {
    renderPage();
    expect(screen.getByRole('heading', { level: 1, name: 'Users' })).toBeInTheDocument();
    expect(await screen.findByText('alice@test.com')).toBeInTheDocument();
    expect(screen.getByText('Never')).toBeInTheDocument();
    expect(screen.getByRole('searchbox', { name: 'Search users' })).toBeInTheDocument();
    expect(screen.getByTestId('end-user-roles')).toBeInTheDocument();
  });

  test('search narrows the list and an empty result says so', async () => {
    renderPage();
    await screen.findByText('alice@test.com');
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search users' }), 'bob');
    expect(screen.queryByText('alice@test.com')).not.toBeInTheDocument();
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search users' }), 'zzz');
    expect(screen.getByText('No users match your search.')).toBeInTheDocument();
  });

  test('no users yet says so', async () => {
    renderPage('admin', []);
    expect(await screen.findByText('No users have signed up yet.')).toBeInTheDocument();
  });

  test('a list that fails shows the server reason, not an empty table', async () => {
    renderPage('admin', 'fail');
    expect(await screen.findByRole('alert')).toHaveTextContent('auth service is down');
    expect(screen.queryByText('No users have signed up yet.')).not.toBeInTheDocument();
  });

  test('an admin can disable a user', async () => {
    vi.mocked(api.patch).mockResolvedValue({ data: {} } as never);
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Disable alice@test.com' }));
    expect(api.patch).toHaveBeenCalledWith('/projects/p1/auth/users/1', { enabled: false });
  });

  test('a refused change shows the reason', async () => {
    vi.mocked(api.patch).mockRejectedValue({ response: { status: 403, data: { error: 'cannot disable the last admin' } } });
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Enable bob@test.com' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('cannot disable the last admin');
  });

  test('deleting asks for the address, then deletes', async () => {
    vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'Delete alice@test.com' }));
    const dialog = await screen.findByRole('dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Delete User' });
    expect(confirm).toBeDisabled();
    await userEvent.type(within(dialog).getByRole('textbox'), 'alice@test.com');
    await userEvent.click(confirm);
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/projects/p1/auth/users/1'));
  });

  test('a developer sees the users but no controls', async () => {
    renderPage('developer');
    await screen.findByText('alice@test.com');
    await waitFor(() => expect(screen.getByTestId('auth-users-readonly')).toHaveTextContent(/Admin/));
    expect(screen.queryByRole('button', { name: /Disable|Enable|Delete/ })).not.toBeInTheDocument();
    expect(screen.getByText('Active')).toBeInTheDocument();
  });

  test('an admin sees no read-only note', async () => {
    renderPage('admin');
    await screen.findByRole('button', { name: 'Disable alice@test.com' });
    expect(screen.queryByTestId('auth-users-readonly')).not.toBeInTheDocument();
  });
});
