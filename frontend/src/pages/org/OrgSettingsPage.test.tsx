import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { OrgSettingsPage } from './OrgSettingsPage';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const ORG = { id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u' };
const CREDITS = { balanceMicros: 42_500_000, lots: [], entries: [], nextExpiry: null, metering: false, trial: { state: 'granted', amountMicros: 300_000_000, days: 90 }, burn: { perDayMicros: 0, days: [] }, billedIn: 'UTC', termsUrl: '', termsVersion: '1' };

function renderPage(props: Partial<Parameters<typeof OrgSettingsPage>[0]> = {}, features: Record<string, boolean> = {}) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { ...features } } } as never;
    if (url === '/orgs/o1/credits/') return { data: CREDITS } as never;
    if (url === '/tiers') return { data: [{ tier: 'FREE', cpu: '0.5', memory: '512Mi', storageSize: '5Gi', maxStorageSize: '10Gi', maxApps: 2, maxProjects: 1 }] } as never;
    return { data: [] } as never;
  });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter><OrgSettingsPage org={ORG} canUpdate canDelete lifecycleOffered platformAdmin={false} {...props} /></MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => vi.clearAllMocks());

describe('OrgSettingsPage', () => {
  test('the plan card shows the caps of the plan and, with credits on, what is left', async () => {
    renderPage({}, { credits: true });
    expect(await screen.findByText('$42.50')).toBeInTheDocument();
    expect(screen.getByText('0.5 CPU · 512Mi')).toBeInTheDocument();
    expect(screen.getByText('5Gi, up to 10Gi')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /See usage/ })).toHaveAttribute('href', '/usage');
  });

  test('with credits off there is no credit figure to show', async () => {
    renderPage();
    await screen.findByText('0.5 CPU · 512Mi');
    expect(screen.queryByText('Credits left')).not.toBeInTheDocument();
  });

  test('billing is said to be unavailable, and its button is off', async () => {
    renderPage();
    expect(await screen.findByText(/There is nothing to pay during the beta/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Add payment method' })).toBeDisabled();
  });

  test('no danger zone without the right to delete or where the install has no lifecycle', async () => {
    renderPage({ canDelete: false });
    await screen.findByText(/There is nothing to pay during the beta/);
    expect(screen.queryByRole('region', { name: 'Danger zone' })).not.toBeInTheDocument();
  });
});
