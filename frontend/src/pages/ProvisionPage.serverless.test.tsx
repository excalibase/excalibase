import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ProvisionPage } from './ProvisionPage';
import { api } from '../api/client';
import { listMyOrgs } from '../api/orgs';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('../api/orgs', () => ({ listMyOrgs: vi.fn() }));
vi.mock('react-router-dom', async () => {
  const actual = await vi.importActual<typeof import('react-router-dom')>('react-router-dom');
  return { ...actual, useNavigate: () => vi.fn() };
});

const CATALOG = { documentDbRef: 'v', majors: [{ major: '17', available: true, documentDb: true }] };

function renderPage(options: { serverless: boolean; tier: string; singleHost?: boolean }) {
  vi.mocked(listMyOrgs).mockResolvedValue([{ id: 'org-1', name: 'Acme', slug: 'acme', tier: options.tier, ownerId: 'u1' }]);
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', singleHost: options.singleHost ?? false, serverless: options.serverless, features: {} } } as never;
    if (url === '/postgres/catalog') return { data: CATALOG } as never;
    if (url === '/tiers') return { data: [{ tier: options.tier, version: 1, maxProjects: 5, instances: 1, maxCopies: 1, storageSize: '5Gi', memory: '512Mi', cpu: '0.5' }] } as never;
    throw new Error(`unexpected GET ${url}`);
  });
  vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'p-1' } } as never);
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
      <MemoryRouter><ProvisionPage /></MemoryRouter>
    </QueryClientProvider>,
  );
}

async function loaded() {
  // The plan card only renders after /orgs, /tiers and /config answered, so what follows is not vacuous.
  await screen.findByTestId('provision-org-plan');
  await screen.findByText(/512Mi/);
}

async function create(user: ReturnType<typeof userEvent.setup>) {
  await user.type(screen.getByPlaceholderText('my-database'), 'shop');
  await user.click(await screen.findByTestId('pg-version-17'));
  await user.click(screen.getByTestId('provision-submit'));
}

describe('ProvisionPage serverless choice', () => {
  beforeEach(() => vi.clearAllMocks());

  test('Free starts on serverless but sends nothing until the user picks: the server applies its default', async () => {
    const user = userEvent.setup();
    renderPage({ serverless: true, tier: 'FREE' });
    await loaded();
    expect(await screen.findByTestId('provision-serverless-on')).toBeChecked();
    await create(user);
    expect(vi.mocked(api.post).mock.calls[0][1]).not.toHaveProperty('serverless');
  });

  test('a Free user who picks always-on sends it', async () => {
    const user = userEvent.setup();
    renderPage({ serverless: true, tier: 'FREE' });
    await loaded();
    await user.click(await screen.findByTestId('provision-serverless-off'));
    await create(user);
    expect(api.post).toHaveBeenCalledWith('/provision', expect.objectContaining({ serverless: false }), expect.anything());
  });

  test('a paid plan starts on always-on and the user can switch', async () => {
    const user = userEvent.setup();
    renderPage({ serverless: true, tier: 'STANDARD' });
    await loaded();
    expect(await screen.findByTestId('provision-serverless-off')).toBeChecked();
    await user.click(screen.getByTestId('provision-serverless-on'));
    await create(user);
    expect(api.post).toHaveBeenCalledWith('/provision', expect.objectContaining({ serverless: true }), expect.anything());
  });

  test('is absent, and nothing is sent, where the platform does not offer serverless or on a single host', async () => {
    const user = userEvent.setup();
    const off = renderPage({ serverless: false, tier: 'FREE' });
    await loaded();
    expect(screen.queryByTestId('provision-serverless')).not.toBeInTheDocument();
    await create(user);
    expect(vi.mocked(api.post).mock.calls[0][1]).not.toHaveProperty('serverless');
    off.unmount();
    renderPage({ serverless: true, tier: 'FREE', singleHost: true });
    await loaded();
    expect(screen.queryByTestId('provision-serverless')).not.toBeInTheDocument();
  });
});
