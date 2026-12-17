import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { CampaignHistory } from './CampaignHistory';
import { api } from '../../../../api/client';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const campaign = {
  campaign: 'dec-2026-goodwill', amountMicros: 100_000_000, reason: 'December goodwill credit', createdBy: 'admin-1', createdAt: '2026-12-20T09:00:00Z',
  filter: { createdBefore: '2026-12-20T00:00:00Z', excludeGranted: false }, orgs: 123, applied: 80, pending: 43, appliedMicros: 8_000_000_000, pendingMicros: 4_300_000_000,
};
const setup = () => render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><CampaignHistory /></QueryClientProvider>);

beforeEach(() => vi.clearAllMocks());

describe('Campaign history', () => {
  test('lists each campaign with its applied and pending counts and amounts', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: { campaigns: [campaign] } } as never);
    setup();
    expect(await screen.findByText('dec-2026-goodwill')).toBeInTheDocument();
    expect(vi.mocked(api.get)).toHaveBeenCalledWith('/admin/console/credits/bulk-grants');
    expect(screen.getByText('80 · $8,000.00')).toBeInTheDocument();
    expect(screen.getByText('43 · $4,300.00')).toBeInTheDocument();
    expect(screen.getByText('$100.00')).toBeInTheDocument();
  });

  test('says so when there are no campaigns', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: { campaigns: [] } } as never);
    setup();
    expect(await screen.findByText('No campaigns yet.')).toBeInTheDocument();
  });

  test('a failed read says that nothing changed', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 500, data: {} } });
    setup();
    expect(await screen.findByText(/could not be loaded/)).toBeInTheDocument();
  });
});
