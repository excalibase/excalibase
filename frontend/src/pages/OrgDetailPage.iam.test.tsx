import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { OrgDetailPage } from './OrgDetailPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const org = { id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u-owner' };
const members = [
  { orgId: 'o1', userId: 'u-owner', role: 'owner', email: 'owner@x.test', username: 'owner' },
  { orgId: 'o1', userId: 'u-admin', role: 'admin', email: 'admin@x.test', username: 'admin' },
  { orgId: 'o1', userId: 'u-dev', role: 'developer', email: 'dev@x.test', username: 'dev' },
];
const IAM = '/orgs/o1/iam';
const policies = [
  { id: 'Viewer', name: 'Viewer', managed: true, version: 1, denyBearing: false, document: { version: 1, statements: [] } },
  { id: 'pol-1', name: 'deployers', managed: false, version: 1, denyBearing: false, document: { version: 1, statements: [] } },
];

const roleOfSignedIn = () => members.find((m) => m.userId === useAuthStore.getState().user?.id)?.role ?? 'developer';
const accessOf = () => {
  const role = roleOfSignedIn();
  const admin = role === 'owner' || role === 'admin';
  const actions = ['org:Update', 'iam:InviteMember', 'iam:UpdateMember', 'iam:RemoveMember', 'iam:WritePolicy', 'project:Create'];
  return { actions: { ...Object.fromEntries(actions.map((a) => [a, admin])), 'org:Delete': role === 'owner' } };
};

function mockReads(features: Record<string, boolean>) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    const bodies: Record<string, unknown> = {
      '/config': { deploymentMode: 'cloud', features },
      '/orgs/o1': org,
      '/orgs/o1/my-access': accessOf(),
      '/orgs/o1/members': members,
      '/orgs/o1/invites': [],
      '/provision': [],
      [`${IAM}/policies/`]: { policies },
      [`${IAM}/members/u-dev/policies/`]: { attachments: [{ policy: 'Viewer', managed: true, scope: '*', denyBearing: false }] },
      [`${IAM}/service-accounts/`]: { serviceAccounts: [{ id: 'sa1', orgId: 'o1', name: 'ci', createdAt: '2026-12-01T00:00:00Z' }] },
    };
    return url in bodies ? Promise.resolve({ data: bodies[url] } as never) : Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderPage(path = '/orgs/o1') {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
      <MemoryRouter initialEntries={[path]}>
        <Routes><Route path="/orgs/:orgId" element={<OrgDetailPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const signInAs = (id: string, username: string) => useAuthStore.getState().setAuth({ id, username, email: `${username}@x.test`, role: 'user' });
const iamCalls = () => vi.mocked(api.get).mock.calls.map(([url]) => String(url)).filter((url) => url.includes('/iam/'));

describe('OrgDetailPage access (iam)', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    signInAs('u-owner', 'owner');
  });

  test('with the feature on an owner sees the Access tab with policies and service accounts', async () => {
    const u = userEvent.setup();
    mockReads({ iam: true });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /^access$/i }));
    expect(await screen.findByText('deployers')).toBeInTheDocument();
    await u.click(screen.getByRole('button', { name: /service accounts/i }));
    expect(await screen.findByText('ci')).toBeInTheDocument();
  });

  test('with the feature off there is no Access tab and no policy call is made', async () => {
    const u = userEvent.setup();
    mockReads({ iam: false });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /members/i }));
    await screen.findByText('dev@x.test');
    expect(screen.queryByRole('button', { name: /^access$/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /policies for/i })).not.toBeInTheDocument();
    expect(iamCalls()).toEqual([]);
  });

  test('a developer, below Admin, sees none of it and calls none of it', async () => {
    const u = userEvent.setup();
    signInAs('u-dev', 'dev');
    mockReads({ iam: true });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /members/i }));
    await screen.findByText('admin@x.test');
    expect(screen.queryByRole('button', { name: /^access$/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /policies for/i })).not.toBeInTheDocument();
    expect(iamCalls()).toEqual([]);
  });

  test('an admin sees the Access tab', async () => {
    signInAs('u-admin', 'admin');
    mockReads({ iam: true });
    renderPage();
    expect(await screen.findByRole('button', { name: /^access$/i })).toBeInTheDocument();
  });

  test('a member\'s policies open under the member, and attaching sends the policy and scope', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: null } as never);
    mockReads({ iam: true });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /members/i }));
    await u.click(await screen.findByRole('button', { name: 'Policies for dev' }));
    const held = await screen.findByTestId('held-row');
    expect(held).toHaveTextContent('Viewer');
    await u.selectOptions(screen.getByLabelText('Policy'), 'pol-1');
    await u.click(screen.getByRole('button', { name: 'Attach' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${IAM}/members/u-dev/policies/`, { policy: 'pol-1', scope: '*' }));
  });

  test('a member\'s detach goes to the policy at its scope, and a refusal shows the server text', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 403, data: { error: 'only an Owner may take this policy away' } } });
    mockReads({ iam: true });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /members/i }));
    await u.click(await screen.findByRole('button', { name: 'Policies for dev' }));
    await u.click(within(await screen.findByTestId('held-row')).getByRole('button', { name: /detach/i }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${IAM}/members/u-dev/policies/Viewer?scope=*`));
    expect(await screen.findByRole('alert')).toHaveTextContent('only an Owner may take this policy away');
  });

  test('with studio_v2 on, ?tab=access opens the Access tab; with it off it is ignored', async () => {
    mockReads({ iam: true, studio_v2: true });
    const first = renderPage('/orgs/o1?tab=access');
    expect(await screen.findByTestId('policies-section')).toBeInTheDocument();
    first.unmount();
    mockReads({ iam: true, studio_v2: false });
    renderPage('/orgs/o1?tab=access');
    await screen.findByRole('button', { name: /^access$/i });
    expect(screen.queryByTestId('policies-section')).not.toBeInTheDocument();
  });
});
