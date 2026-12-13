import { describe, test, expect, beforeEach, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { OrgDetailPage } from './OrgDetailPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() },
}));

const org = { id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u-owner' };
const members = [
  { orgId: 'o1', userId: 'u-owner', role: 'owner', email: 'owner@x.test', username: 'owner' },
  { orgId: 'o1', userId: 'u-dev', role: 'developer', email: 'dev@x.test', username: 'dev' },
];
const invites = [{ id: 1, orgId: 'o1', email: 'waiting@x.test', role: 'viewer', invitedBy: 'u-owner' }];
const projects = [
  { projectId: 'p-mine', orgId: 'o1', status: 'READY', tier: 'FREE' },
  { projectId: 'p-other', orgId: 'o2', status: 'READY', tier: 'FREE' },
];

const ALL_ACTIONS = ['org:Update', 'org:Delete', 'iam:InviteMember', 'iam:UpdateMember', 'iam:RemoveMember', 'iam:WritePolicy', 'project:Create'];
const ROLE_ACTIONS: Record<string, string[]> = {
  owner: ALL_ACTIONS,
  admin: ALL_ACTIONS.filter((a) => a !== 'org:Delete'),
  developer: [],
};
const accessOf = (role: string) => ({ actions: Object.fromEntries(ALL_ACTIONS.map((a) => [a, ROLE_ACTIONS[role].includes(a)])) });

// The signed-in person's role, as the server's answer would reflect it.
const roleOfSignedIn = () => members.find((m) => m.userId === useAuthStore.getState().user?.id)?.role ?? 'developer';

function mockReads(features: Record<string, boolean> = {}, deploymentMode: 'cloud' | 'selfhosted' = 'cloud') {
  vi.mocked(api.get).mockImplementation((url: string) => {
    const bodies: Record<string, unknown> = {
      '/config': { deploymentMode, features },
      '/orgs/o1': org,
      '/orgs/o1/my-access': accessOf(roleOfSignedIn()),
      '/orgs/o1/members': members,
      '/orgs/o1/invites': invites,
      '/provision': projects,
      '/orgs/o1/retained-backups': { retentionDays: 14, backups: [{ id: 'bk-1', projectId: 'prj-1', projectName: 'old shop', kind: 'valkey', serviceId: 'vk-1', type: 'full', status: 'COMPLETED', sizeBytes: 10, takenAt: '2026-12-01T00:00:00Z', deletedAt: '2026-12-05T00:00:00Z', retainedUntil: '2026-12-19T00:00:00Z' }] },
    };
    if (url in bodies) return Promise.resolve({ data: bodies[url] } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderPage(path = '/orgs/o1') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/orgs/:orgId" element={<OrgDetailPage />} />
        <Route path="/orgs" element={<div data-testid="orgs-list">ORGS</div>} />
        <Route path="/provision" element={<div data-testid="provision">PROVISION</div>} />
        <Route path="/project/:projectId" element={<div data-testid="project">PROJECT</div>} />
      </Routes>
    </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function openMembers(u: ReturnType<typeof userEvent.setup>) {
  renderPage();
  await u.click(await screen.findByRole('button', { name: /members/i }));
}

async function invite(u: ReturnType<typeof userEvent.setup>, email: string) {
  await u.click(screen.getByRole('button', { name: /invite member/i }));
  await u.type(screen.getByPlaceholderText('user@example.com'), email);
  await u.click(screen.getByRole('button', { name: /^invite$/i }));
}

describe('OrgDetailPage', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().setAuth({ id: 'u-owner', username: 'owner', email: 'owner@x.test', role: 'user' });
    mockReads();
  });

  test('lists only this org\'s projects and opens one', async () => {
    const u = userEvent.setup();
    renderPage();
    expect(await screen.findByText('p-mine')).toBeInTheDocument();
    expect(screen.queryByText('p-other')).not.toBeInTheDocument();
    await u.click(screen.getByText('p-mine'));
    expect(await screen.findByTestId('project')).toBeInTheDocument();
  });

  test('inviting an address with no account shows its one-time link', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'pending', inviteLink: '/register?invite=tok' } } as never);
    await openMembers(u);
    await invite(u, 'new@x.test');

    expect(await screen.findByTestId('invite-link')).toHaveValue(`${window.location.origin}/register?invite=tok`);
    expect(screen.getByTestId('invite-link-notice')).toHaveTextContent('new@x.test');
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/members', { email: 'new@x.test', role: 'developer' });
  });

  test('inviting an existing account shows no link', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'invited' } } as never);
    await openMembers(u);
    await invite(u, 'dev2@x.test');

    await waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(screen.queryByTestId('invite-link-notice')).not.toBeInTheDocument();
  });

  // The server files a pending invite for every address and never looks an account up, so the form must not promise
  // that an existing account is added at once.
  test('the invite help says the person joins by accepting, not that an account is added at once', async () => {
    const u = userEvent.setup();
    await openMembers(u);
    await u.click(screen.getByRole('button', { name: /invite/i }));
    const help = await screen.findByText(/joins when they accept the invite/i);
    expect(help).toHaveTextContent(/verified address/i);
    expect(screen.queryByText(/added at once/i)).not.toBeInTheDocument();
  });

  test('a refused invite is reported', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'failed to create invite' } } });
    await openMembers(u);
    await invite(u, 'new@x.test');

    expect(await screen.findByText('failed to create invite')).toBeInTheDocument();
  });

  test('pending invites are listed and members can be managed', async () => {
    const u = userEvent.setup();
    vi.mocked(api.patch).mockResolvedValue({ data: null } as never);
    vi.mocked(api.delete).mockResolvedValue({ data: null } as never);
    await openMembers(u);

    expect(screen.getByText('waiting@x.test')).toBeInTheDocument();
    const devRow = screen.getByText('dev@x.test').closest('div.flex') as HTMLElement;
    await u.selectOptions(within(devRow.parentElement as HTMLElement).getByRole('combobox'), 'viewer');
    expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/u-dev', { role: 'viewer' });

    await u.click(screen.getByTitle('Remove member'));
    expect(api.delete).toHaveBeenCalledWith('/orgs/o1/members/u-dev');
  });

  test('settings list the backups held for deleted projects only while project containers are on', async () => {
    const u = userEvent.setup();
    mockReads({ projectcontainers: true });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    expect(await screen.findByText('old shop')).toBeInTheDocument();
  });

  test('a developer sees no held backups and the list is never requested', async () => {
    const u = userEvent.setup();
    useAuthStore.getState().setAuth({ id: 'u-dev', username: 'dev', email: 'dev@x.test', role: 'user' });
    mockReads({ projectcontainers: true });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /members/i }));
    expect(await screen.findByText('dev@x.test')).toBeInTheDocument();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    expect(screen.queryByTestId('org-plan')).toBeNull();
    expect(screen.queryByTestId('held-backups')).toBeNull();
    expect(screen.queryByText('old shop')).toBeNull();
    expect(vi.mocked(api.get).mock.calls.map(([url]) => url)).not.toContain('/orgs/o1/retained-backups');
  });

  test('settings show no held backups while project containers are off', async () => {
    const u = userEvent.setup();
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    await screen.findByTestId('org-plan');
    expect(screen.queryByTestId('held-backups')).toBeNull();
  });

  test('settings show the plan read-only to the org owner and delete the org', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockResolvedValue({ data: null } as never);
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));

    expect(screen.queryByLabelText('Tier')).not.toBeInTheDocument();
    expect(screen.getByTestId('org-plan')).toHaveTextContent('FREE');

    await u.click(screen.getByRole('button', { name: /delete/i }));
    expect(await screen.findByTestId('orgs-list')).toBeInTheDocument();
  });

  // A self-hosted install has one permanent organization: its delete answers 405, so the button is not offered.
  test('on a self-hosted install the owner is not offered Delete Organization', async () => {
    const u = userEvent.setup();
    mockReads({}, 'selfhosted');
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    await screen.findByTestId('org-plan');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(screen.queryByRole('button', { name: /delete organization/i })).not.toBeInTheDocument();
  });

  test('on a cloud install the owner is offered Delete Organization', async () => {
    const u = userEvent.setup();
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    expect(await screen.findByRole('button', { name: /delete organization/i })).toBeInTheDocument();
  });

  test('a platform admin changes the plan', async () => {
    const u = userEvent.setup();
    useAuthStore.getState().setAuth({ id: 'u-owner', username: 'owner', email: 'owner@x.test', role: 'platform_admin' });
    vi.mocked(api.patch).mockResolvedValue({ data: { ...org, tier: 'STANDARD' } } as never);
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));

    await u.selectOptions(screen.getByLabelText('Tier'), 'STANDARD');
    expect(api.patch).toHaveBeenCalledWith('/orgs/o1', { tier: 'STANDARD' });
  });
});

// EXC-555: these failed silently (or spun forever on a failed load).
describe('OrgDetailPage — refusals say why', () => {
  const refusal = (error: string) => ({
    message: 'Request failed with status code 409',
    response: { status: 409, data: { error } },
  });

  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().setAuth({ id: 'u-owner', username: 'owner', email: 'owner@x.test', role: 'platform_admin' });
    mockReads();
    vi.spyOn(window, 'confirm').mockReturnValue(true);
  });

  test('an organization that cannot be loaded says so instead of spinning', async () => {
    vi.mocked(api.get).mockRejectedValue({ message: 'x', response: { status: 403, data: { error: 'you are not a member of this organization' } } });
    renderPage();
    expect(await screen.findByTestId('org-load-error')).toHaveTextContent('you are not a member of this organization');
  });

  test('an invite that was sent but whose member list cannot reload says the list is stale', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'invited' } } as never);
    await openMembers(u);
    vi.mocked(api.get).mockImplementation((url: string) =>
      url === '/orgs/o1/members'
        ? Promise.reject(refusal('the member list is busy'))
        : Promise.resolve({ data: [] } as never));
    await invite(u, 'dev2@x.test');
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent('the member list is busy');
    expect(screen.queryByTestId('invite-error')).not.toBeInTheDocument();
  });

  test('a refused member removal shows the reason', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockRejectedValue(refusal('the last owner cannot be removed'));
    await openMembers(u);
    await u.click((await screen.findAllByTitle('Remove member'))[0]);
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent('the last owner cannot be removed');
  });

  test('a refused role change shows the reason', async () => {
    const u = userEvent.setup();
    vi.mocked(api.patch).mockRejectedValue(refusal('only owners can make admins'));
    await openMembers(u);
    await u.selectOptions(await screen.findByLabelText('Role for dev'), 'admin');
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent('only owners can make admins');
  });

  test('a refused organization delete shows the reason and stays', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockRejectedValue(refusal('delete the organization’s projects first'));
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    await u.click(screen.getByRole('button', { name: /delete organization/i }));
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent('projects first');
    expect(screen.queryByTestId('orgs-list')).not.toBeInTheDocument();
  });

  test('a refused tier change shows the reason', async () => {
    const u = userEvent.setup();
    vi.mocked(api.patch).mockRejectedValue(refusal('the cluster has no room for this tier'));
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    await u.selectOptions(screen.getByLabelText('Tier'), 'STANDARD');
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent('no room for this tier');
  });

  test('a double-clicked invite sends one request', async () => {
    const u = userEvent.setup();
    let finish: (value: unknown) => void = () => {};
    vi.mocked(api.post).mockImplementation(() => new Promise((resolve) => { finish = resolve; }) as never);
    await openMembers(u);
    await u.click(screen.getByRole('button', { name: /invite member/i }));
    await u.type(screen.getByPlaceholderText('user@example.com'), 'new@x.test');
    const send = screen.getByRole('button', { name: /^invite$/i });
    fireEvent.click(send);
    fireEvent.click(send);
    finish({ data: { status: 'invited' } });
    await waitFor(() => expect(api.post).toHaveBeenCalledTimes(1));
  });

  describe('?tab= is honoured only with studio_v2 on', () => {
    beforeEach(() => {
      useAuthStore.setState({ user: { id: 'u-owner', username: 'owner', email: 'owner@x.test', role: 'user' }, isAuthenticated: true });
    });

    test('flag on: ?tab=members opens the members tab', async () => {
      mockReads({ studio_v2: true });
      renderPage('/orgs/o1?tab=members');
      expect(await screen.findByText('waiting@x.test')).toBeInTheDocument();
    });

    test('flag off: ?tab=members is ignored and the projects tab opens', async () => {
      mockReads({ studio_v2: false });
      renderPage('/orgs/o1?tab=members');
      expect(await screen.findByText('p-mine')).toBeInTheDocument();
      expect(screen.queryByText('waiting@x.test')).not.toBeInTheDocument();
    });
  });
});

describe('OrgDetailPage buttons follow the server\'s answers', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().setAuth({ id: 'u-owner', username: 'owner', email: 'owner@x.test', role: 'user' });
  });

  function answerWith(actions: Record<string, boolean>) {
    mockReads();
    const base = vi.mocked(api.get).getMockImplementation() as (url: string) => Promise<never>;
    vi.mocked(api.get).mockImplementation((url: string) =>
      url === '/orgs/o1/my-access' ? (Promise.resolve({ data: { actions } }) as never) : base(url),
    );
  }

  test('a person who may not invite sees no invite button, once the answer is in', async () => {
    const u = userEvent.setup();
    answerWith({ 'iam:InviteMember': false, 'project:Create': true });
    renderPage();
    await screen.findByRole('button', { name: /new project/i });
    await u.click(await screen.findByRole('button', { name: /members/i }));
    await screen.findByText('dev@x.test');
    expect(screen.queryByRole('button', { name: /invite member/i })).toBeNull();
  });

  test('a person who may invite sees the button', async () => {
    const u = userEvent.setup();
    answerWith({ 'iam:InviteMember': true });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /members/i }));
    expect(await screen.findByRole('button', { name: /invite member/i })).toBeInTheDocument();
  });

  test('an admin who may change the org but not delete it sees no delete button', async () => {
    const u = userEvent.setup();
    answerWith({ 'org:Update': true, 'org:Delete': false });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    await screen.findByTestId('org-plan');
    expect(screen.queryByRole('button', { name: /delete organization/i })).toBeNull();
  });

  test('the owner sees the delete button', async () => {
    const u = userEvent.setup();
    answerWith({ 'org:Update': true, 'org:Delete': true });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /settings/i }));
    expect(await screen.findByRole('button', { name: /delete organization/i })).toBeInTheDocument();
  });

  test('role change and removal follow their own answers', async () => {
    const u = userEvent.setup();
    answerWith({ 'iam:UpdateMember': true, 'iam:RemoveMember': false });
    renderPage();
    await u.click(await screen.findByRole('button', { name: /members/i }));
    await screen.findByLabelText('Role for dev');
    expect(screen.queryByTitle('Remove member')).toBeNull();
  });

  test('nothing is offered when the answer cannot be read', async () => {
    const u = userEvent.setup();
    mockReads();
    const base = vi.mocked(api.get).getMockImplementation() as (url: string) => Promise<never>;
    vi.mocked(api.get).mockImplementation((url: string) =>
      url === '/orgs/o1/my-access' ? (Promise.reject(new Error('down')) as never) : base(url),
    );
    renderPage();
    await u.click(await screen.findByRole('button', { name: /members/i }));
    await screen.findByText('dev@x.test');
    expect(screen.queryByRole('button', { name: /invite member/i })).toBeNull();
    expect(screen.queryByTitle('Remove member')).toBeNull();
  });
});
