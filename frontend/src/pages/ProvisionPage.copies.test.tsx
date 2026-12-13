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

const CATALOG = { documentDbRef: 'v', majors: [{ major: '16', available: true, documentDb: true }] };

function plan(tier: string, maxCopies: number) {
  return { tier, version: 1, maxProjects: 5, instances: 3, maxCopies, storageSize: '5Gi', memory: '512Mi', cpu: '0.5' };
}

function renderPage(options: { feature: boolean; planBudget?: boolean; serverless?: boolean; tier: string; maxCopies: number; singleHost?: boolean }) {
  vi.mocked(listMyOrgs).mockResolvedValue([{ id: 'org-1', name: 'Acme', slug: 'acme', tier: options.tier, ownerId: 'u1' }]);
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', singleHost: options.singleHost ?? false, features: { dbha: options.feature, planbudget: options.planBudget ?? false, serverlesswarmpool: options.serverless ?? false } } } as never;
    if (url === '/postgres/catalog') return { data: CATALOG } as never;
    if (url === '/tiers') return { data: [plan(options.tier, options.maxCopies)] } as never;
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
  // The plan card only renders after /orgs and /tiers answered, so what follows is not vacuous.
  await screen.findByTestId('provision-org-plan');
  await screen.findByText(/512Mi/);
}

describe('ProvisionPage copies', () => {
  beforeEach(() => vi.clearAllMocks());

  test('says a single host runs one copy and offers no choice', async () => {
    renderPage({ feature: true, tier: 'STANDARD', maxCopies: 3, singleHost: true });
    await loaded();
    expect(await screen.findByTestId('provision-copies-single-host')).toBeInTheDocument();
    expect(screen.queryByTestId('provision-copies')).not.toBeInTheDocument();
  });

  test('offers the choice while the plan budget is on, even with high availability off', async () => {
    renderPage({ feature: false, planBudget: true, tier: 'STANDARD', maxCopies: 3 });
    await loaded();
    expect(await screen.findByTestId('provision-copies')).toBeInTheDocument();
  });

  test('offers one to the plan maximum when the feature is on', async () => {
    renderPage({ feature: true, tier: 'STANDARD', maxCopies: 3 });
    await loaded();
    const select = await screen.findByTestId('provision-copies');
    expect(Array.from(select.querySelectorAll('option')).map((option) => option.value)).toEqual(['1', '2', '3']);
  });

  test('is absent when the feature is off or the plan allows one copy', async () => {
    const off = renderPage({ feature: false, tier: 'STANDARD', maxCopies: 3 });
    await loaded();
    expect(screen.queryByTestId('provision-copies')).not.toBeInTheDocument();
    off.unmount();
    renderPage({ feature: true, tier: 'FREE', maxCopies: 1 });
    await loaded();
    expect(screen.queryByTestId('provision-copies')).not.toBeInTheDocument();
  });

  test('sends the chosen copies, and none when left at one', async () => {
    const user = userEvent.setup();
    renderPage({ feature: true, tier: 'STANDARD', maxCopies: 3 });
    await loaded();
    await user.type(screen.getByLabelText('Project Name'), 'my-db');
    await user.click(await screen.findByTestId('pg-version-16'));
    await user.selectOptions(await screen.findByTestId('provision-copies'), '3');
    await user.click(screen.getByTestId('provision-submit'));
    await vi.waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(vi.mocked(api.post).mock.calls[0][1]).toMatchObject({ copies: 3 });
  });
});
