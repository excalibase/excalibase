import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { SingleGrantPanel } from './SingleGrantPanel';
import { api } from '../../../../api/client';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const king = { id: 'org-king', name: 'King', slug: 'king', tier: 'FREE', ownerId: 'u-king', ownerEmail: 'king@example.test', ownerStatus: 'active', projectCount: 1, runningApps: 0, cpuCores: 0, memoryMb: 0, creditMicros: 300_000_000 };
const setup = () => render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><SingleGrantPanel /></QueryClientProvider>);

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(api.get).mockResolvedValue({ data: { items: [king], total: 1 } } as never);
  vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
});

describe('Grant to one org', () => {
  test('finds an organization and grants it $200 with a reason and a two-step code', async () => {
    setup();
    await screen.findByText('king@example.test · balance $300.00');
    await userEvent.click(screen.getByRole('button', { name: 'Grant credit' }));
    await userEvent.type(screen.getByLabelText('Amount in dollars'), '200');
    await userEvent.type(screen.getByLabelText('Reason'), 'goodwill after the outage');
    await userEvent.type(screen.getByLabelText('Two-step code'), '123456');
    await userEvent.click(screen.getByRole('button', { name: 'Add credit' }));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    const [url, body] = vi.mocked(api.post).mock.calls[0];
    expect(url).toBe('/admin/console/orgs/org-king/credits');
    expect(body).toMatchObject({ amountMicros: 200_000_000, stepUpCode: '123456' });
    expect(await screen.findByRole('status')).toHaveTextContent('Credit changed for king.');
  });

  test('typing in the search asks the server for matches', async () => {
    setup();
    await screen.findByText('King');
    await userEvent.type(screen.getByLabelText('Find an organization'), 'kin');
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([, config]) => (config as { params?: { q?: string } })?.params?.q === 'kin')).toBe(true));
  });

  test('says so when nothing matches', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: { items: [], total: 0 } } as never);
    setup();
    expect(await screen.findByText('No organization matches.')).toBeInTheDocument();
  });
});
