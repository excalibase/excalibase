import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { BillingStartBanner } from './BillingStartBanner';
import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { useMemberOrgs } from '../../../hooks/useMemberOrgs';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';
import { useOrgSelection } from '../../../stores/org-selection';
import { creditOverview } from '../../../test/homeFixtures';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const NOW = new Date('2026-12-20T10:00:00Z');
const STARTS = '2027-01-15T00:00:00Z';
const ORG = { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u1', role: 'developer' };

interface Setup {
  readonly userId?: string;
  readonly startsAt?: string;
  readonly credits?: boolean;
  readonly orgs?: unknown[];
}

// Reports when the config and the org list have both answered, so "the banner is absent" is only
// ever asserted after the data it depends on has arrived.
function Loaded() {
  const config = useFeatureEnabled('credits');
  const orgs = useMemberOrgs();
  return config.isLoading || orgs.isLoading ? null : <p data-testid="loaded">loaded</p>;
}

function renderBanner({ userId = 'u1', startsAt, credits = true, orgs = [ORG] }: Setup = {}) {
  useAuthStore.setState({ user: { id: userId, username: 'dev', email: 'dev@example.test', role: 'user' }, isAuthenticated: true });
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/orgs') return Promise.resolve({ data: orgs });
    if (url.startsWith('/orgs/org-') && url.endsWith('/credits/')) return Promise.resolve({ data: creditOverview({ balanceMicros: 300_000_000 }) });
    return Promise.resolve({
      data: { deploymentMode: 'cloud', features: { credits }, credits: { termsVersion: 'v1', termsUrl: 'https://example.test/terms', billingStartsAt: startsAt } },
    });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <Loaded />
        <BillingStartBanner />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const banner = () => screen.queryByTestId('billing-start-banner');

describe('the billing start notice', () => {
  beforeEach(() => {
    localStorage.clear();
    useOrgSelection.setState({ orgId: null });
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(NOW);
  });
  afterEach(() => vi.useRealTimers());

  test('announces the date, the credit it covers and links the terms while the date is ahead', async () => {
    renderBanner({ startsAt: STARTS });
    const notice = await screen.findByTestId('billing-start-banner');
    expect(notice).toHaveTextContent('Usage billing starts on 15 Jan 2027 (UTC). Nothing is charged before then.');
    await waitFor(() => expect(notice).toHaveTextContent('drawn from your $300.00 credit until it is used up or expires'));
    expect(screen.getByRole('link', { name: /terms/i })).toHaveAttribute('href', 'https://example.test/terms');
  });

  test('is absent when no date is set', async () => {
    renderBanner({});
    await screen.findByTestId('loaded');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs/org-1/credits/'));
    expect(banner()).toBeNull();
  });

  test('is absent once the date has come', async () => {
    renderBanner({ startsAt: '2026-12-20T09:59:59Z' });
    await screen.findByTestId('loaded');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs/org-1/credits/'));
    expect(banner()).toBeNull();
  });

  test('is absent where credits are off', async () => {
    renderBanner({ startsAt: STARTS, credits: false });
    await screen.findByTestId('loaded');
    expect(banner()).toBeNull();
  });

  test('is absent for a person who belongs to no org', async () => {
    renderBanner({ startsAt: STARTS, orgs: [] });
    await screen.findByTestId('loaded');
    expect(banner()).toBeNull();
  });

  test('is absent when the date cannot be read', async () => {
    renderBanner({ startsAt: 'next month' });
    await screen.findByTestId('loaded');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs/org-1/credits/'));
    expect(banner()).toBeNull();
  });

  test('can be dismissed, stays dismissed on the next visit and returns for a new date', async () => {
    const first = renderBanner({ startsAt: STARTS });
    await userEvent.click(await screen.findByRole('button', { name: /dismiss/i }));
    expect(banner()).toBeNull();
    first.unmount();

    const second = renderBanner({ startsAt: STARTS });
    await screen.findByTestId('loaded');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs/org-1/credits/'));
    expect(banner()).toBeNull();
    second.unmount();

    renderBanner({ startsAt: '2027-02-01T00:00:00Z' });
    expect(await screen.findByTestId('billing-start-banner')).toBeInTheDocument();
  });

  test('a dismissal belongs to the person and the org, so another person or org still sees the notice', async () => {
    const first = renderBanner({ startsAt: STARTS });
    await userEvent.click(await screen.findByRole('button', { name: /dismiss the billing start notice/i }));
    first.unmount();
    const otherPerson = renderBanner({ startsAt: STARTS, userId: 'u2' });
    expect(await screen.findByTestId('billing-start-banner')).toBeInTheDocument();
    otherPerson.unmount();
    useOrgSelection.setState({ orgId: null });
    renderBanner({ startsAt: STARTS, orgs: [{ ...ORG, id: 'org-2', name: 'Globex' }] });
    expect(await screen.findByTestId('billing-start-banner')).toBeInTheDocument();
  });

  test('shows the date in UTC whatever the zone of the browser', async () => {
    renderBanner({ startsAt: '2027-01-15T23:30:00Z' });
    expect(await screen.findByTestId('billing-start-banner')).toHaveTextContent('15 Jan 2027 (UTC)');
  });

  test('can still be dismissed when the browser refuses to store it', async () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    renderBanner({ startsAt: STARTS });
    await userEvent.click(await screen.findByRole('button', { name: /dismiss/i }));
    expect(banner()).toBeNull();
    vi.restoreAllMocks();
  });
});
