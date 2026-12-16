import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { OrgV2Page } from './OrgV2Page';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';
import { useHeldSecret } from '../../stores/held-secret';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const ORG = { id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u-me' };
const MEMBERS = [{ orgId: 'o1', userId: 'u-me', role: 'owner', email: 'me@x.test', username: 'me' }];
const PROJECTS = [
  { projectId: 'p-mine', projectName: 'reading-list', orgId: 'o1', status: 'ACTIVE', tier: 'FREE' },
  { projectId: 'p-other', orgId: 'o2', status: 'ACTIVE', tier: 'FREE' },
];
const POLICIES = [{ id: 'ReadOnly', name: 'ReadOnly', managed: true, version: 1, denyBearing: false, document: { version: 1, statements: [] } }];
const OWNER = ['org:Update', 'org:Delete', 'iam:InviteMember', 'iam:UpdateMember', 'iam:RemoveMember', 'iam:WritePolicy', 'project:Create'];

let current = ORG;

interface Setup { actions?: string[]; iam?: boolean; cloud?: boolean; projects?: unknown[]; orgFail?: boolean; role?: string }

function Where() {
  const loc = useLocation();
  return <p data-testid="where">{loc.pathname}{loc.search}</p>;
}

function setup(path: string, { actions = OWNER, iam = true, cloud = true, projects = PROJECTS, orgFail = false, role = 'user' }: Setup = {}) {
  current = ORG;
  useAuthStore.setState({ user: { id: 'u-me', username: 'me', email: 'me@x.test', role }, isAuthenticated: true });
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: cloud ? 'cloud' : 'selfhosted', features: { iam, studio_v2: true, projectcontainers: true } } } as never;
    if (url === '/orgs/o1') {
      if (orgFail) throw { response: { status: 404, data: { error: 'organization not found' } } };
      return { data: current } as never;
    }
    if (url === '/orgs/o1/my-access') return { data: { actions: Object.fromEntries(actions.map((a) => [a, true])) } } as never;
    if (url === '/orgs/o1/members') return { data: MEMBERS } as never;
    if (url === '/orgs/o1/invites') return { data: [] } as never;
    if (url === '/provision') return { data: projects } as never;
    if (url === '/orgs/o1/iam/policies/') return { data: { policies: POLICIES } } as never;
    if (url === '/orgs/o1/iam/service-accounts/') return { data: { serviceAccounts: [] } } as never;
    if (url.startsWith('/orgs/o1/iam/members/')) return { data: { attachments: [] } } as never;
    if (url === '/orgs/o1/retained-backups') return { data: { backups: [], retentionDays: 30 } } as never;
    if (url === '/tiers') return { data: [{ tier: 'FREE', cpu: '0.5', memory: '512Mi', storageSize: '5Gi', maxStorageSize: '10Gi', maxApps: 2, maxProjects: 1 }] } as never;
    throw new Error(`unexpected GET ${url}`);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/orgs/:orgId" element={<><OrgV2Page /><Where /></>} />
          <Route path="/orgs" element={<><p>All organizations</p><Where /></>} />
          <Route path="/provision" element={<Where />} />
          <Route path="/project/:id" element={<Where />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  useHeldSecret.setState({ holders: [] });
  vi.mocked(api.patch).mockReset();
  vi.mocked(api.delete).mockReset();
});
afterEach(() => vi.restoreAllMocks());

describe('Access (IAM)', () => {
  test('switching sections asks first while an invite link is held, and stays when refused', async () => {
    setup('/orgs/o1?tab=members');
    await screen.findByRole('region', { name: 'Users' });
    useHeldSecret.setState({ holders: ['invite-link'] });
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    await userEvent.click(screen.getByRole('tab', { name: 'Service accounts' }));
    expect(confirm).toHaveBeenCalledOnce();
    expect(screen.getByRole('tab', { name: 'Users' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('region', { name: 'Users' })).toBeInTheDocument();
    confirm.mockReturnValue(true);
    await userEvent.click(screen.getByRole('tab', { name: 'Service accounts' }));
    expect(screen.getByRole('tab', { name: 'Service accounts' })).toHaveAttribute('aria-selected', 'true');
  });

  test('switching sections does not ask when nothing is held', async () => {
    setup('/orgs/o1?tab=members');
    await screen.findByRole('region', { name: 'Users' });
    const confirm = vi.spyOn(window, 'confirm');
    await userEvent.click(screen.getByRole('tab', { name: 'Policies' }));
    expect(confirm).not.toHaveBeenCalled();
    expect(screen.getByRole('tab', { name: 'Policies' })).toHaveAttribute('aria-selected', 'true');
  });

  test('?tab=members opens Users, with the sections an Admin may see as tabs', async () => {
    setup('/orgs/o1?tab=members');
    expect(await screen.findByRole('heading', { level: 1, name: 'Access (IAM)' })).toBeInTheDocument();
    const tabs = within(screen.getByRole('tablist', { name: 'Access sections' }));
    expect(tabs.getAllByRole('tab').map((t) => t.textContent)).toEqual(['Users', 'Service accounts', 'Policies']);
    expect(tabs.getByRole('tab', { name: 'Users' })).toHaveAttribute('aria-selected', 'true');
    expect(await screen.findByRole('region', { name: 'Users' })).toBeInTheDocument();
  });

  test('an old ?tab=access link lands on the policies, as it did before', async () => {
    setup('/orgs/o1?tab=access');
    expect(await screen.findByRole('region', { name: 'Policies' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Policies' })).toHaveAttribute('aria-selected', 'true');
  });

  test('a tab click shows that section and keeps it in the address', async () => {
    setup('/orgs/o1?tab=members');
    await userEvent.click(await screen.findByRole('tab', { name: 'Service accounts' }));
    expect(await screen.findByRole('region', { name: 'Service accounts' })).toBeInTheDocument();
    expect(screen.getByTestId('where')).toHaveTextContent('section=accounts');
  });

  test('someone who may not write policies sees Users only, and no tab strip to nowhere', async () => {
    setup('/orgs/o1?tab=members', { actions: [] });
    expect(await screen.findByRole('region', { name: 'Users' })).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Policies' })).not.toBeInTheDocument();
  });

  test('with the iam feature off an Admin still has Users only', async () => {
    setup('/orgs/o1?tab=members', { iam: false });
    expect(await screen.findByRole('region', { name: 'Users' })).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Service accounts' })).not.toBeInTheDocument();
  });

  test('an unknown organization says so', async () => {
    setup('/orgs/o1?tab=members', { orgFail: true });
    expect(await screen.findByTestId('org-load-error')).toHaveTextContent('organization not found');
  });
});

describe('Organization settings', () => {
  test('?tab=settings shows General, Plan, Billing and the danger zone', async () => {
    setup('/orgs/o1?tab=settings');
    expect(await screen.findByRole('heading', { level: 1, name: 'Organization settings' })).toBeInTheDocument();
    expect(await screen.findByRole('form', { name: 'General' })).toBeInTheDocument();
    for (const name of ['Plan', 'Billing', 'Danger zone']) expect(await screen.findByRole('region', { name })).toBeInTheDocument();
    expect(screen.getByLabelText('Organization ID')).toHaveValue('o1');
    expect(screen.getByLabelText('Organization ID')).toHaveAttribute('readonly');
    expect(within(screen.getByRole('region', { name: 'Plan' })).getByText('Free')).toBeInTheDocument();
  });

  test('saving the name sends only the name', async () => {
    setup('/orgs/o1?tab=settings');
    vi.mocked(api.patch).mockImplementation(async () => {
      current = { ...ORG, name: 'Acme Inc' };
      return { data: current } as never;
    });
    const name = await screen.findByLabelText('Organization name');
    await userEvent.clear(name);
    await userEvent.type(name, 'Acme Inc');
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/orgs/o1', { name: 'Acme Inc' }));
    expect(await screen.findByText('Saved')).toBeInTheDocument();
    // The organization is read again with its new name; the confirmation and the field must survive that.
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([url]) => url === '/orgs/o1').length).toBeGreaterThan(1));
    expect(screen.getByText('Saved')).toBeInTheDocument();
    expect(screen.getByLabelText('Organization name')).toHaveValue('Acme Inc');
  });

  test('a refused rename is shown', async () => {
    setup('/orgs/o1?tab=settings');
    vi.mocked(api.patch).mockRejectedValue({ response: { status: 400, data: { error: 'the name is too long' } } });
    const name = await screen.findByLabelText('Organization name');
    await userEvent.type(name, 'x');
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByText('the name is too long')).toBeInTheDocument();
  });

  test('without the right to update, the name is read-only and there is no Save', async () => {
    setup('/orgs/o1?tab=settings', { actions: [] });
    expect(await screen.findByLabelText('Organization name')).toHaveAttribute('readonly');
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Danger zone' })).not.toBeInTheDocument();
  });

  test('only platform staff choose the plan, and the change is sent', async () => {
    setup('/orgs/o1?tab=settings', { role: 'platform_admin' });
    vi.mocked(api.patch).mockResolvedValue({ data: { ...ORG, tier: 'STANDARD' } } as never);
    await userEvent.selectOptions(await screen.findByLabelText('Tier'), 'STANDARD');
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/orgs/o1', { tier: 'STANDARD' }));
  });

  test('an organization with projects cannot be deleted, names them, and the button stays off', async () => {
    setup('/orgs/o1?tab=settings');
    const zone = await screen.findByRole('region', { name: 'Danger zone' });
    expect(await within(zone).findByText('This organization cannot be deleted yet.')).toBeInTheDocument();
    expect(within(zone).getByRole('link', { name: 'reading-list' })).toHaveAttribute('href', '/project/p-mine');
    expect(within(zone).queryByText('p-other')).not.toBeInTheDocument();
    expect(within(zone).getByRole('button', { name: 'Delete organization' })).toBeDisabled();
  });

  test('an empty organization is deleted only after its name is typed, then the list opens', async () => {
    setup('/orgs/o1?tab=settings', { projects: [PROJECTS[1]] });
    vi.mocked(api.delete).mockResolvedValue({ data: null } as never);
    const zone = await screen.findByRole('region', { name: 'Danger zone' });
    const button = within(zone).getByRole('button', { name: 'Delete organization' });
    await waitFor(() => expect(within(zone).queryByText('This organization cannot be deleted yet.')).not.toBeInTheDocument());
    expect(button).toBeDisabled();
    await userEvent.type(within(zone).getByLabelText('Type Acme to confirm'), 'Acm');
    expect(button).toBeDisabled();
    await userEvent.type(within(zone).getByLabelText('Type Acme to confirm'), 'e');
    expect(button).toBeEnabled();
    await userEvent.click(button);
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/orgs/o1'));
    expect(await screen.findByText('All organizations')).toBeInTheDocument();
  });

  test('a server refusal of the delete stays on screen', async () => {
    setup('/orgs/o1?tab=settings', { projects: [] });
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 409, data: { error: 'it still has backups' } } });
    const zone = await screen.findByRole('region', { name: 'Danger zone' });
    await userEvent.type(within(zone).getByLabelText('Type Acme to confirm'), 'Acme');
    await userEvent.click(within(zone).getByRole('button', { name: 'Delete organization' }));
    expect(await screen.findByText('it still has backups')).toBeInTheDocument();
  });

  test('a self-hosted install has no organization delete', async () => {
    setup('/orgs/o1?tab=settings', { cloud: false });
    await screen.findByRole('form', { name: 'General' });
    expect(screen.queryByRole('region', { name: 'Danger zone' })).not.toBeInTheDocument();
  });

  test('the held backups of the organization are still on the page', async () => {
    setup('/orgs/o1?tab=settings');
    expect(await screen.findByRole('heading', { name: /backups kept from deleted projects/i })).toBeInTheDocument();
  });
});

describe('Projects of the organization', () => {
  test('the default tab lists this organization\'s projects only, and offers a new one', async () => {
    setup('/orgs/o1');
    expect(await screen.findByRole('heading', { level: 1, name: 'Acme' })).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: /reading-list/ })).toHaveAttribute('href', '/project/p-mine');
    expect(screen.queryByText(/p-other/)).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('link', { name: 'New project' }));
    expect(screen.getByTestId('where')).toHaveTextContent('/provision');
  });

  test('says so when there are none', async () => {
    setup('/orgs/o1', { projects: [] });
    expect(await screen.findByText('No projects yet')).toBeInTheDocument();
  });
});
