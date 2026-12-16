import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ServiceAccountsSection } from './ServiceAccountsSection';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const BASE = '/orgs/o1/iam/service-accounts/';
const accounts = [
  { id: 'sa1', orgId: 'o1', name: 'ci', createdAt: '2026-12-01T00:00:00Z' },
  { id: 'sa2', orgId: 'o1', name: 'old-bot', createdAt: '2026-11-01T00:00:00Z', disabledAt: '2026-12-02T00:00:00Z' },
];

function mockReads() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    const bodies: Record<string, unknown> = {
      '/orgs/o1/iam/policies/': { policies: [{ id: 'Viewer', name: 'Viewer', managed: true }] },
      [BASE]: { serviceAccounts: accounts },
      [`${BASE}sa1/keys/`]: { keys: [] },
      [`${BASE}sa1/policies/`]: { attachments: [{ policy: 'Viewer', managed: true, scope: '*', denyBearing: false }] },
    };
    return url in bodies ? Promise.resolve({ data: bodies[url] } as never) : Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderSection() {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
      <MemoryRouter><ServiceAccountsSection orgId="o1" /></MemoryRouter>
    </QueryClientProvider>,
  );
}

const rowOf = async (name: string) => (await screen.findByText(name)).closest('[data-testid="service-account"]') as HTMLElement;

describe('ServiceAccountsSection', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockReads();
  });

  test('lists accounts and marks a disabled one', async () => {
    renderSection();
    expect(within(await rowOf('ci')).queryByText('Disabled')).not.toBeInTheDocument();
    expect(within(await rowOf('old-bot')).getByText('Disabled')).toBeInTheDocument();
  });

  test('creates an account by name', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: accounts[0] } as never);
    renderSection();
    await screen.findByText('ci');
    await u.click(screen.getByRole('button', { name: 'New service account' }));
    await u.type(screen.getByLabelText('Account name'), 'deployer');
    await u.click(screen.getByRole('button', { name: 'Create account' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(BASE, { name: 'deployer' }));
  });

  test('a refused create shows the server text', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'a service account with that name exists' } } });
    renderSection();
    await screen.findByText('ci');
    await u.click(screen.getByRole('button', { name: 'New service account' }));
    await u.type(screen.getByLabelText('Account name'), 'ci');
    await u.click(screen.getByRole('button', { name: 'Create account' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('a service account with that name exists');
  });

  test('disables an enabled account and enables a disabled one', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: null } as never);
    renderSection();
    await u.click(within(await rowOf('ci')).getByRole('button', { name: 'Disable ci' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${BASE}sa1/disable`));
    await u.click(within(await rowOf('old-bot')).getByRole('button', { name: 'Enable old-bot' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${BASE}sa2/enable`));
  });

  test('deleting asks first', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockResolvedValue({ data: null } as never);
    renderSection();
    const row = await rowOf('ci');
    await u.click(within(row).getByRole('button', { name: 'Delete ci' }));
    await u.click(screen.getByTestId('modal-cancel'));
    expect(api.delete).not.toHaveBeenCalled();
    await u.click(within(row).getByRole('button', { name: 'Delete ci' }));
    await u.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${BASE}sa1`));
  });

  test('a refused delete or disable shows the server text', async () => {
    const u = userEvent.setup();
    const refusal = { response: { status: 403, data: { error: 'an account holding more than you hold is for an Owner' } } };
    vi.mocked(api.delete).mockRejectedValue(refusal);
    vi.mocked(api.post).mockRejectedValue(refusal);
    renderSection();
    const row = await rowOf('ci');
    await u.click(within(row).getByRole('button', { name: 'Delete ci' }));
    await u.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent('for an Owner');
    await u.click(within(row).getByRole('button', { name: 'Disable ci' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${BASE}sa1/disable`));
    expect(await screen.findByRole('alert')).toHaveTextContent('for an Owner');
  });

  test('managing an account shows its keys and its policies', async () => {
    const u = userEvent.setup();
    renderSection();
    await u.click(within(await rowOf('ci')).getByRole('button', { name: 'Manage ci' }));
    expect(await screen.findByTestId('account-keys')).toBeInTheDocument();
    expect(await screen.findByTestId('held-row')).toHaveTextContent('Viewer');
    expect(api.get).toHaveBeenCalledWith(`${BASE}sa1/keys/`);
    expect(api.get).toHaveBeenCalledWith(`${BASE}sa1/policies/`);
  });

  test('a list that fails to load shows the server text', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 500, data: { error: 'store down' } } });
    renderSection();
    expect(await screen.findByRole('alert')).toHaveTextContent('store down');
  });
});
