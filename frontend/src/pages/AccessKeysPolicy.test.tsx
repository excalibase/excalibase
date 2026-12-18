import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AccessKeysPage } from './AccessKeysPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

const TOKENS_PATH = '/auth/tokens';
const POLICIES_MINE = '/orgs/org-mine/iam/policies/';
const POLICIES_OTHER = '/orgs/org-other/iam/policies/';
const FUTURE = '2099-01-01T00:00:00Z';
const SECRET = 'S3cretValue_abcdefghijklmnopqrstuvwxyz0123456';

const plainKey = {
  id: 'EXCKPLAIN0000001', accessKeyId: 'EXCKPLAIN0000001', tokenPrefix: 'EXCKPLAIN0000001', name: 'plain key',
  scopes: 'read', createdAt: '2026-09-27T01:00:00Z', expiresAt: FUTURE,
};
const policyKey = {
  id: 'EXCKPOLICY000002', accessKeyId: 'EXCKPOLICY000002', tokenPrefix: 'EXCKPOLICY000002', name: 'ci narrow',
  scopes: 'read', createdAt: '2026-09-27T01:00:00Z', expiresAt: FUTURE, policyId: 'pol-deploy',
};

const policies = (extra: unknown[] = []) => ({
  policies: [
    { id: 'AdminAccess', name: 'AdminAccess', managed: true },
    { id: 'pol-deploy', name: 'Deploy only', managed: false },
    ...extra,
  ],
});

interface World {
  features?: Record<string, boolean>;
  role?: string;
  tokens?: unknown[];
  mineRoles?: string;
  mine?: unknown;
  otherPolicies?: unknown;
}

function mockWorld(world: World = {}) {
  const features = world.features ?? { accesskeys: true, iam: true, iamenforce: true };
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features } } as never;
    if (url === TOKENS_PATH) return { data: world.tokens ?? [plainKey, policyKey] } as never;
    if (url === '/provision') {
      return { data: [
        { projectId: 'proj-mine', projectName: 'storefront', orgId: 'org-mine' },
        { projectId: 'proj-other', projectName: 'blog', orgId: 'org-other' },
      ] } as never;
    }
    if (url === '/orgs') {
      return { data: [
        { id: 'org-mine', name: 'Mine', slug: 'mine', tier: 'FREE', ownerId: 'u', role: world.role ?? 'admin' },
        { id: 'org-other', name: 'Other', slug: 'other', tier: 'FREE', ownerId: 'u', role: 'viewer' },
      ] } as never;
    }
    if (url === POLICIES_MINE) {
      if (world.mine instanceof Error) throw world.mine;
      return { data: world.mine ?? policies() } as never;
    }
    if (url === POLICIES_OTHER) return { data: world.otherPolicies ?? policies() } as never;
    throw new Error(`unexpected GET ${url}`);
  });
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter><AccessKeysPage /></MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...view, client };
}

const optionTexts = (select: HTMLElement) => within(select).getAllByRole('option').map((o) => o.textContent);

async function openForm(u: ReturnType<typeof userEvent.setup>) {
  await screen.findByText('EXCKPLAIN0000001');
  await u.click(screen.getByRole('button', { name: 'Create access key' }));
  return screen.findByRole('dialog', { name: 'Create access key' });
}

const POLICY_LABEL = 'Narrow with a policy (optional)';

describe('Access keys page: key policies', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockWorld();
  });

  test('an admin picks a custom policy; managed policies are not offered', async () => {
    const u = userEvent.setup();
    renderPage();
    const dialog = await openForm(u);
    const picker = await within(dialog).findByLabelText(POLICY_LABEL);
    await waitFor(() => expect(optionTexts(picker)).toContain('Deploy only (Mine)'));
    expect(optionTexts(picker)).toEqual(['No policy: your own access', 'Deploy only (Mine)']);
    expect(api.get).not.toHaveBeenCalledWith(POLICIES_OTHER);
  });

  test('creating with a policy sends its id and limits the project list to the policy org', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: {
      token: `EXCKNEW00000000001.${SECRET}`, accessKeyId: 'EXCKNEW00000000001', secretAccessKey: SECRET,
      prefix: 'EXCKNEW00000000001', name: 'narrow', scopes: 'read', expiresAt: FUTURE,
    } } as never);
    renderPage();
    const dialog = await openForm(u);
    const picker = await within(dialog).findByLabelText(POLICY_LABEL);
    await waitFor(() => expect(optionTexts(picker)).toContain('Deploy only (Mine)'));
    await u.selectOptions(picker, 'pol-deploy');
    expect(optionTexts(within(dialog).getByLabelText('Project'))).toEqual(['All projects in Mine', 'storefront']);
    await u.type(within(dialog).getByLabelText('Key name'), 'narrow');
    await u.click(within(dialog).getByRole('button', { name: 'Create key' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(TOKENS_PATH, expect.objectContaining({
      name: 'narrow', scopes: ['read'], expiresIn: '90d', policyId: 'pol-deploy',
    })));
    expect(await screen.findByText('Access key created')).toBeInTheDocument();
  });

  test('a chosen policy that is no longer offered stops the create instead of minting a broader key', async () => {
    const u = userEvent.setup();
    const { client } = renderPage();
    const dialog = await openForm(u);
    const picker = await within(dialog).findByLabelText(POLICY_LABEL);
    await waitFor(() => expect(optionTexts(picker)).toContain('Deploy only (Mine)'));
    await u.selectOptions(picker, 'pol-deploy');
    mockWorld({ mine: { policies: [{ id: 'AdminAccess', name: 'AdminAccess', managed: true }] } });
    await client.invalidateQueries();
    await waitFor(() => expect(optionTexts(within(dialog).getByLabelText(POLICY_LABEL))).not.toContain('Deploy only (Mine)'));
    await u.type(within(dialog).getByLabelText('Key name'), 'n');
    await u.click(within(dialog).getByRole('button', { name: 'Create key' }));
    expect(await within(dialog).findByText(/policy you chose is no longer available/i)).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('no policy chosen sends no policyId', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { token: 'EXCKA.s', accessKeyId: 'EXCKA', secretAccessKey: 's', prefix: 'EXCKA', name: 'n' } } as never);
    renderPage();
    const dialog = await openForm(u);
    await within(dialog).findByLabelText(POLICY_LABEL);
    await u.type(within(dialog).getByLabelText('Key name'), 'n');
    await u.click(within(dialog).getByRole('button', { name: 'Create key' }));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(vi.mocked(api.post).mock.calls[0][1]).not.toHaveProperty('policyId');
  });

  test('a developer or viewer gets no picker, and no policy request is made', async () => {
    mockWorld({ role: 'developer' });
    const u = userEvent.setup();
    renderPage();
    const dialog = await openForm(u);
    await within(dialog).findByRole('option', { name: 'storefront' });
    expect(within(dialog).queryByLabelText(POLICY_LABEL)).not.toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalledWith(POLICIES_MINE);
  });


  test('a failure to load policies says so but still allows a plain key', async () => {
    mockWorld({ mine: new Error('down') });
    const u = userEvent.setup();
    renderPage();
    const dialog = await openForm(u);
    expect(await within(dialog).findByText(/could not load your policies/i)).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Create key' })).toBeEnabled();
    expect(optionTexts(within(dialog).getByLabelText(POLICY_LABEL))).toEqual(['No policy: your own access']);
  });

  test('the picker is disabled and says loading until the policies arrive', async () => {
    let release: (v: unknown) => void = () => undefined;
    const slow = new Promise((resolve) => { release = resolve; });
    mockWorld();
    const base = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url === POLICIES_MINE) await slow;
      return base(url);
    });
    const u = userEvent.setup();
    renderPage();
    const dialog = await openForm(u);
    const picker = await within(dialog).findByLabelText(POLICY_LABEL);
    expect(picker).toBeDisabled();
    expect(optionTexts(picker)).toEqual(['Loading policies...']);
    release(undefined);
    await waitFor(() => expect(picker).toBeEnabled());
  });
});
