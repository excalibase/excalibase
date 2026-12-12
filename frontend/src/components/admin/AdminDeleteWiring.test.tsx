import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from '../../api/client';
import { UsersAdminTable } from './v2/UsersAdminTable';
import { AdminUserDetailPage } from '../../pages/AdminUserDetailPage';
import { useAuthStore } from '../../stores/auth-store';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

// EXC-989: the admin console's user delete, in the users table and on the account page, behind accountdelete.

const CUSTOMER = { id: 'u-1', email: 'dev1@acme.test', username: 'dev1', emailVerified: true, role: 'user', status: 'active', orgCount: 1, projectCount: 1, runningApps: 0 };
const STAFF = { ...CUSTOMER, id: 'u-3', email: 'ops@acme.test', role: 'platform_admin' };
const WHEN = '2026-11-27T10:00:00Z';
const DETAIL = {
  profile: { id: 'u-1', email: CUSTOMER.email, username: 'dev1', role: 'user', status: 'active', emailVerified: true, signedUpAt: WHEN, trust: { state: 'trusted' } },
  suspension: { suspended: false }, suspensions: [], trustHistory: [], orgs: [], projects: [], signIn: [], audit: [],
};

function mockGets(accountdelete: boolean) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { accountdelete, studio_v2: true } } } as never;
    if (url === '/admin/console/users') return { data: { items: [CUSTOMER, STAFF], total: 2 } } as never;
    if (url === '/admin/accounts/u-1') return { data: DETAIL } as never;
    return { data: [] } as never;
  });
}

function renderUi(ui: React.ReactElement, path = '/') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes><Route path="/admin/users/:userId" element={ui} /><Route path="/" element={ui} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...view, client };
}

async function typeAndDelete(email: string) {
  const dialog = screen.getByRole('dialog');
  await userEvent.type(within(dialog).getByRole('textbox'), email);
  await userEvent.click(within(dialog).getByRole('button', { name: 'Delete account' }));
}

describe('admin user delete', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().setAuth({ id: 'boss', username: 'boss', email: 'boss@acme.test', role: 'platform_admin' });
  });
  afterEach(() => useAuthStore.getState().clearAuth());

  test('the users table offers no delete while accountdelete is off', async () => {
    mockGets(false);
    const { client } = renderUi(<UsersAdminTable />);
    const row = (await screen.findByText(CUSTOMER.email)).closest('tr')!;
    await waitFor(() => expect(client.getQueryState(['config'])?.status).toBe('success'));
    expect(within(row).getByRole('button', { name: 'Suspend' })).toBeInTheDocument();
    expect(within(row).queryByRole('button', { name: 'Delete' })).not.toBeInTheDocument();
  });

  test('a customer row is deleted after typing the address; a 202 says the account is off and waits for its projects', async () => {
    mockGets(true);
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { status: 'pending' } } as never);
    renderUi(<UsersAdminTable />);
    const row = (await screen.findByText(CUSTOMER.email)).closest('tr')!;
    const staffRow = screen.getByText(STAFF.email).closest('tr')!;
    expect(within(staffRow).queryByRole('button', { name: 'Delete' })).not.toBeInTheDocument();
    await userEvent.click(await within(row).findByRole('button', { name: 'Delete' }));
    await typeAndDelete(CUSTOMER.email);
    expect(await screen.findByTestId('admin-delete-outcome')).toHaveTextContent(/switched off/);
    expect(api.delete).toHaveBeenCalledWith('/auth/users/u-1');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('the account page names the shared orgs a 409 refuses for', async () => {
    mockGets(true);
    vi.mocked(api.delete).mockRejectedValueOnce({
      response: { status: 409, data: { error: 'transfer ownership of your shared organizations first', orgs: [{ id: 'o1', name: 'Cust Co', otherMembers: 3 }] } },
    });
    renderUi(<AdminUserDetailPage />, '/admin/users/u-1');
    await userEvent.click(await screen.findByRole('button', { name: 'Delete account' }));
    await typeAndDelete(CUSTOMER.email);
    const notice = await screen.findByTestId('admin-delete-outcome');
    expect(notice).toHaveTextContent('Cust Co (3 other members)');
    expect(notice).toHaveTextContent(/another Owner/);
  });

  test('the account page is read again after a delete, so it stops showing the old status', async () => {
    mockGets(true);
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 200, data: { status: 'deleted' } } as never);
    renderUi(<AdminUserDetailPage />, '/admin/users/u-1');
    const reads = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/admin/accounts/u-1').length;
    await userEvent.click(await screen.findByRole('button', { name: 'Delete account' }));
    expect(reads()).toBe(1);
    await typeAndDelete(CUSTOMER.email);
    await screen.findByTestId('admin-delete-outcome');
    await waitFor(() => expect(reads()).toBe(2));
  });

  test('a purged account keeps the deleted notice when the page reads it again and gets 404', async () => {
    mockGets(true);
    let purged = false;
    const base = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(async (url: string, ...rest: unknown[]) => {
      if (url === '/admin/accounts/u-1' && purged) throw Object.assign(new Error('not found'), { response: { status: 404 } });
      return base(url, ...(rest as []));
    });
    vi.mocked(api.delete).mockImplementationOnce(async () => { purged = true; return { status: 200, data: { status: 'deleted' } } as never; });
    renderUi(<AdminUserDetailPage />, '/admin/users/u-1');
    await userEvent.click(await screen.findByRole('button', { name: 'Delete account' }));
    await typeAndDelete(CUSTOMER.email);
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([url]) => url === '/admin/accounts/u-1')).toHaveLength(2));
    expect(await screen.findByTestId('admin-delete-outcome')).toBeInTheDocument();
    expect(screen.queryByText('That account was not found.')).not.toBeInTheDocument();
  });

  test('the account page offers no delete while accountdelete is off', async () => {
    mockGets(false);
    const { client } = renderUi(<AdminUserDetailPage />, '/admin/users/u-1');
    await screen.findByRole('heading', { name: CUSTOMER.email });
    await waitFor(() => expect(client.getQueryState(['config'])?.status).toBe('success'));
    expect(screen.getByRole('button', { name: 'Suspend account' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete account' })).not.toBeInTheDocument();
  });
});
