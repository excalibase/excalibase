import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from '../api/client';
import { AdminUserDetailPage } from './AdminUserDetailPage';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const WHEN = '2026-11-27T10:00:00Z';
const detail = (over: Record<string, unknown> = {}) => ({
  profile: { id: 'u1', email: 'cust@x.test', username: 'cust', role: 'user', status: 'active', emailVerified: true, emailVerifiedAt: WHEN, signedUpAt: WHEN, lastLoginAt: WHEN, lastLoginIp: '203.0.113.9', tempMail: true,
    trust: { state: 'limited', method: 'github', reason: 'account too young', decidedAt: WHEN } },
  suspension: { suspended: false },
  suspensions: [{ action: 'user.suspend', actorEmail: 'boss@x.test', reason: 'proxy node', at: WHEN }, { action: 'user.unsuspend', actorEmail: 'boss@x.test', reason: 'appeal accepted', at: WHEN }],
  trustHistory: [{ to: 'limited', method: 'github', reason: 'account too young', actor: 'system', at: WHEN }],
  orgs: [{ id: 'o1', name: 'Cust Co', slug: 'cust-co', tier: 'FREE', role: 'owner', owner: true }, { id: 'o2', name: 'Other Co', slug: 'other-co', tier: 'STANDARD', role: 'developer', owner: false }],
  projects: [{ projectId: 'p1', name: 'shop', orgId: 'o1', orgName: 'Cust Co', status: 'ACTIVE' }],
  signIn: [{ kind: 'provider', provider: 'github', email: 'cust@x.test', linkedAt: WHEN }],
  audit: [{ id: '5', at: WHEN, actorEmail: 'boss@x.test', action: 'user.suspend', resource: 'user', resourceId: 'u1', details: 'proxy node' }],
  ...over,
});

function renderPage(data: unknown, userId = 'u1', role = 'platform_admin') {
  useAuthStore.getState().setAuth({ id: 'boss', username: 'boss', email: 'boss@x.test', role } as never);
  if (data instanceof Error || (data as { response?: unknown }).response) vi.mocked(api.get).mockRejectedValue(data);
  else vi.mocked(api.get).mockResolvedValue({ data } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[`/admin/users/${userId}`]}>
        <Routes><Route path="/admin/users/:userId" element={<AdminUserDetailPage />} /><Route path="/" element={<div>home</div>} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const section = (name: string) => screen.getByRole('region', { name });

describe('AdminUserDetailPage', () => {
  beforeEach(() => vi.clearAllMocks());
  afterEach(() => useAuthStore.getState().clearAuth());

  test.each(['platform_operator', 'platform_viewer', 'user'])('%s is sent home and nothing is read', async (role) => {
    renderPage(detail(), 'u1', role);
    expect(await screen.findByText('home')).toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalled();
  });

  test('shows the profile, trust, orgs with roles, projects, sign-in methods and recent audit', async () => {
    renderPage(detail());
    expect(await screen.findByRole('heading', { name: 'cust@x.test' })).toBeInTheDocument();
    expect(api.get).toHaveBeenCalledWith('/admin/accounts/u1');
    const profile = section('Profile');
    expect(within(profile).getByText('203.0.113.9')).toBeInTheDocument();
    expect(within(profile).getByText('Verified')).toBeInTheDocument();
    expect(within(profile).getByText('temp mail')).toBeInTheDocument();
    const trust = section('Trust');
    expect(within(trust).getByText('Limited')).toBeInTheDocument();
    expect(within(trust).getAllByText(/account too young/)).toHaveLength(2);
    const orgs = section('Organizations');
    expect(within(orgs).getByText('Cust Co')).toBeInTheDocument();
    expect(within(orgs).getByText('developer')).toBeInTheDocument();
    expect(within(section('Projects')).getByRole('link', { name: 'shop' })).toHaveAttribute('href', '/admin?tab=projects&project=p1');
    expect(within(section('Sign-in methods')).getByText(/github/i)).toBeInTheDocument();
    expect(within(section('Recent audit')).getByText('user.suspend')).toBeInTheDocument();
  });

  test('an admin can reset another account\'s two-step sign-in, but is not offered it for their own', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    renderPage(detail());
    const card = within(await screen.findByRole('region', { name: 'Two-step sign-in' }));
    await u.click(card.getByRole('button', { name: 'Reset two-step sign-in' }));
    await u.click(card.getByRole('button', { name: 'Confirm reset' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/users/u1/mfa/reset'));
  });

  test('the admin\'s own account page has no two-step reset', async () => {
    renderPage(detail({ profile: { ...detail().profile, id: 'boss', email: 'boss@x.test' } }), 'boss');
    expect(await screen.findByRole('heading', { name: 'boss@x.test' })).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Two-step sign-in' })).not.toBeInTheDocument();
  });

  test('lists the suspension history with who and why', async () => {
    renderPage(detail());
    const history = within(await screen.findByRole('region', { name: 'Suspension' }));
    expect(history.getByText('Not suspended')).toBeInTheDocument();
    expect(history.getByText('proxy node')).toBeInTheDocument();
    expect(history.getByText('appeal accepted')).toBeInTheDocument();
  });

  test('suspending asks for a reason first and sends nothing until it is confirmed', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { userId: 'u1', status: 'suspended', appsStopped: [], appsRestored: [], appsFailed: [] } } as never);
    renderPage(detail());
    await userEvent.click(await screen.findByRole('button', { name: 'Suspend account' }));
    const dialog = screen.getByRole('dialog', { name: 'Suspend cust@x.test' });
    expect(api.post).not.toHaveBeenCalled();
    const confirm = within(dialog).getByRole('button', { name: 'Suspend' });
    expect(confirm).toBeDisabled();
    await userEvent.type(within(dialog).getByRole('textbox', { name: 'Reason' }), 'abusing the free tier');
    await userEvent.click(confirm);
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/admin/console/users/u1/suspend', { reason: 'abusing the free tier', reasonCode: 'other' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(await screen.findByText(/Account is now suspended/)).toBeInTheDocument();
  });

  test('cancelling the confirmation changes nothing', async () => {
    renderPage(detail());
    await userEvent.click(await screen.findByRole('button', { name: 'Suspend account' }));
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a suspended account offers Unsuspend with a reason and shows why it is suspended', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { userId: 'u1', status: 'active', appsStopped: [], appsRestored: [], appsFailed: [] } } as never);
    renderPage(detail({ profile: { ...detail().profile, status: 'suspended' }, suspension: { suspended: true, reason: 'proxy node', reasonCode: 'proxy', suspendedAt: WHEN } }));
    expect(await screen.findByRole('button', { name: 'Unsuspend account' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Suspend account' })).toBeNull();
    expect(within(section('Suspension')).getByText('Suspended')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Unsuspend account' }));
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason' }), 'appeal accepted');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Unsuspend' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/admin/console/users/u1/unsuspend', { reason: 'appeal accepted' }));
  });

  test('a released account with apps given up offers to start them again, by the same call as a release', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { userId: 'u1', status: 'active', appsStopped: [], appsRestored: [], appsFailed: [] } } as never);
    renderPage(detail({ suspension: { suspended: false, appsGivenUp: 2 } }));
    await userEvent.click(await screen.findByRole('button', { name: 'Start 2 apps again' }));
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason' }), 'the image store is back');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Unsuspend' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/admin/console/users/u1/unsuspend', { reason: 'the image store is back' }));
  });

  test.each([
    [true, 'Not confirmed yet that all its apps and services are closed, since'],
    [false, 'Not confirmed yet that its apps and services are open again'],
  ])('unfinished work is still named after a reload, and goes away by itself once done (suspended %s)', async (suspended, text) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const standing = { suspended, reason: 'proxy node', suspendedAt: suspended ? WHEN : undefined };
      renderPage(detail({ suspension: { ...standing, unfinished: true } }));
      expect(await screen.findByText(new RegExp(text))).toBeInTheDocument();
      vi.mocked(api.get).mockResolvedValue({ data: detail({ suspension: standing }) } as never);
      await vi.advanceTimersByTimeAsync(10_500);
      await waitFor(() => expect(screen.queryByText(/Not confirmed yet/)).toBeNull());
      const asked = vi.mocked(api.get).mock.calls.length;
      await vi.advanceTimersByTimeAsync(30_000);
      expect(api.get).toHaveBeenCalledTimes(asked);
    } finally {
      vi.useRealTimers();
    }
  });

  test('without such apps it does not', async () => {
    renderPage(detail());
    await screen.findByRole('button', { name: 'Suspend account' });
    expect(screen.queryByRole('button', { name: /again/ })).toBeNull();
  });

  test('a suspended account offers its release alone, also with apps an earlier release gave up', async () => {
    renderPage(detail({ suspension: { suspended: true, appsGivenUp: 2 } }));
    await screen.findByRole('button', { name: 'Unsuspend account' });
    expect(screen.queryByRole('button', { name: /again/ })).toBeNull();
  });

  test('an unsuspend that could not restore serving shows it on the page', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { userId: 'u1', status: 'active', appsStopped: [], appsRestored: [], appsFailed: [], servingFailed: [{ projectId: 'proj-9', step: 'public database port', reason: 'project is busy' }] } } as never);
    renderPage(detail({ profile: { ...detail().profile, status: 'suspended' }, suspension: { suspended: true, reason: 'proxy node', reasonCode: 'proxy', suspendedAt: WHEN } }));
    await userEvent.click(await screen.findByRole('button', { name: 'Unsuspend account' }));
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason' }), 'appeal accepted');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Unsuspend' }));
    expect(await screen.findByRole('status')).toHaveTextContent('Serving could not be restored for: proj-9 (public database port: project is busy); tried again by itself.');
    await userEvent.click(screen.getByRole('button', { name: 'Retry unsuspend' }));
    await waitFor(() => expect(vi.mocked(api.post).mock.calls.filter(([url]) => url === '/admin/console/users/u1/unsuspend')).toHaveLength(2));
    expect(api.post).toHaveBeenLastCalledWith('/admin/console/users/u1/unsuspend', { reason: 'appeal accepted' });
  });

  test('a retry that the server refuses says so beside the notice', async () => {
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { userId: 'u1', status: 'active', appsStopped: [], appsRestored: [], appsFailed: [], servingFailed: [{ projectId: 'proj-9', step: 'public database port', reason: 'busy' }] } } as never)
      .mockRejectedValueOnce({ response: { status: 409, data: { error: 'still busy' } } });
    renderPage(detail({ profile: { ...detail().profile, status: 'suspended' }, suspension: { suspended: true, reason: 'proxy node', reasonCode: 'proxy', suspendedAt: WHEN } }));
    await userEvent.click(await screen.findByRole('button', { name: 'Unsuspend account' }));
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason' }), 'appeal accepted');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Unsuspend' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Retry unsuspend' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('still busy');
  });

  test('a refused retry does not come back on a later result after Dismiss', async () => {
    const partial = { data: { userId: 'u1', status: 'active', appsStopped: [], appsRestored: [], appsFailed: [], servingFailed: [{ projectId: 'proj-9', step: 'public database port', reason: 'busy' }] } };
    vi.mocked(api.post)
      .mockResolvedValueOnce(partial as never)
      .mockRejectedValueOnce({ response: { status: 409, data: { error: 'still busy' } } })
      .mockResolvedValueOnce(partial as never);
    renderPage(detail({ profile: { ...detail().profile, status: 'suspended' }, suspension: { suspended: true, reason: 'proxy node', reasonCode: 'proxy', suspendedAt: WHEN } }));
    await userEvent.click(await screen.findByRole('button', { name: 'Unsuspend account' }));
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason' }), 'appeal accepted');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Unsuspend' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Retry unsuspend' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('still busy');
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Unsuspend account' }));
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason' }), 'second appeal');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Unsuspend' }));
    expect(await screen.findByRole('button', { name: 'Retry unsuspend' })).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  test('a server refusal stays in the dialog in the server words', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'platform accounts cannot be suspended' } } });
    renderPage(detail());
    await userEvent.click(await screen.findByRole('button', { name: 'Suspend account' }));
    await userEvent.type(screen.getByRole('textbox', { name: 'Reason' }), 'long enough reason');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Suspend' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('platform accounts cannot be suspended');
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  test('a platform staff account has no suspend action', async () => {
    renderPage(detail({ profile: { ...detail().profile, role: 'platform_admin' } }));
    await screen.findByRole('heading', { name: 'cust@x.test' });
    expect(screen.queryByRole('button', { name: /suspend account/i })).toBeNull();
  });

  test('an account with no history says so in each section', async () => {
    renderPage(detail({ suspensions: [], trustHistory: [], orgs: [], projects: [], audit: [], profile: { ...detail().profile, trust: undefined, tempMail: undefined } }));
    await screen.findByRole('heading', { name: 'cust@x.test' });
    expect(screen.getByText('No organizations.')).toBeInTheDocument();
    expect(screen.getByText('No projects.')).toBeInTheDocument();
    expect(screen.getByText('No audit entries yet.')).toBeInTheDocument();
    expect(screen.getByText('No trust decision recorded.')).toBeInTheDocument();
    expect(screen.getByText('No suspensions on record.')).toBeInTheDocument();
  });

  test('the page opens with the board\'s breadcrumb: Users, then the account', async () => {
    renderPage(detail());
    const crumb = await screen.findByRole('navigation', { name: 'Breadcrumb' });
    expect(within(crumb).getByRole('link', { name: 'Back to users' })).toHaveAttribute('href', '/admin?tab=users');
    expect(crumb).toHaveTextContent(/Users\s*›\s*cust@x\.test/);
  });

  test('an unknown account says so and links back to the console', async () => {
    renderPage({ response: { status: 404, data: { error: 'user not found' } } } as unknown as Error);
    expect(await screen.findByText('That account was not found.')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /Back to users/ })).toHaveAttribute('href', '/admin?tab=users');
  });
});
