import { describe, test, expect, beforeEach, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ClusterSettingsCard } from './ClusterSettingsCard';
import { ClusterPlan } from './ClusterPlan';
import { api } from '../api/client';
import type { DatabaseInstance } from '../types';
import type { ClusterSettings } from '../api/clusterSettings';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const settings: ClusterSettings = {
  projectId: 'p-1',
  tier: 'FREE',
  orgTier: 'STANDARD',
  storageSize: '5Gi',
  storageStart: '5Gi',
  storageLimit: '5Gi',
  storageUsedBytes: 1,
  canChange: true,
  instances: 1,
  maxCopies: 0,
  growRestartsPrimary: false,
  planChangeRestarts: true,
  readLoginOffered: false,
  serverless: false,
  serverlessOffered: false,
  cpu: '0.5',
  memory: '512Mi',
  parameters: {},
  tunableParameters: [],
};

function renderCard(current: ClusterSettings = settings) {
  vi.mocked(api.get).mockResolvedValue({ data: current } as never);
  vi.mocked(api.post).mockResolvedValue({ data: current } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ClusterSettingsCard project={{ projectId: 'p-1', status: 'ACTIVE' } as DatabaseInstance} />
    </QueryClientProvider>,
  );
}

// A datetime-local value this many hours from now, in the browser's own zone.
function localInput(hoursAhead: number): string {
  const at = new Date(Date.now() + hoursAhead * 3600_000);
  const local = new Date(at.getTime() - at.getTimezoneOffset() * 60_000);
  return local.toISOString().slice(0, 16);
}

describe('moving a one-copy database onto a plan', () => {
  beforeEach(() => vi.clearAllMocks());

  test('says it will be unavailable, and restarts now only after a confirm', async () => {
    const user = userEvent.setup();
    renderCard();
    await user.click(await screen.findByTestId('tier-apply-btn'));
    expect(screen.getByText(/one copy.*unavailable for less than a minute/i)).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
    await user.click(screen.getByTestId('modal-confirm'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/provision/p-1/tier', { tier: 'STANDARD', acceptRestart: true }),
    );
  });

  test('takes a later time instead', async () => {
    const user = userEvent.setup();
    renderCard();
    await user.click(await screen.findByTestId('tier-apply-btn'));
    await user.click(screen.getByLabelText('Pick a time'));
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
    const chosen = localInput(5);
    fireEvent.change(screen.getByLabelText('Time of the change'), { target: { value: chosen } });
    await user.click(screen.getByTestId('modal-confirm'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/provision/p-1/tier', {
        tier: 'STANDARD',
        at: new Date(chosen).toISOString(),
      }),
    );
  });

  test.each([
    ['past', -1],
    ['more than 30 days ahead', 31 * 24],
  ])('refuses a time in the %s', async (_name, hours) => {
    const user = userEvent.setup();
    renderCard();
    await user.click(await screen.findByTestId('tier-apply-btn'));
    await user.click(screen.getByLabelText('Pick a time'));
    fireEvent.change(screen.getByLabelText('Time of the change'), { target: { value: localInput(hours) } });
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
  });

  test('shows the planned change and cancels it', async () => {
    const user = userEvent.setup();
    const at = '2027-01-02T03:00:00Z';
    renderCard({ ...settings, scheduledPlanChange: { tier: 'STANDARD', at, missed: false } });
    expect(await screen.findByTestId('planned-change')).toHaveTextContent(new Date(at).toLocaleString());
    await user.click(screen.getByRole('button', { name: 'Cancel the planned move' }));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/provision/p-1/tier', { tier: 'STANDARD', cancelScheduled: true }),
    );
  });

  test('says when a planned change was not made', async () => {
    renderCard({ ...settings, scheduledPlanChange: { tier: 'STANDARD', at: '2027-01-02T03:00:00Z', missed: true } });
    expect(await screen.findByTestId('planned-change')).toHaveTextContent(/was not made/);
  });

  test('a viewer sees the planned change without a way to cancel it', async () => {
    renderCard({
      ...settings,
      canChange: false,
      scheduledPlanChange: { tier: 'STANDARD', at: '2027-01-02T03:00:00Z', missed: false },
    });
    expect(await screen.findByTestId('planned-change')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Cancel the planned move' })).not.toBeInTheDocument();
  });
});

describe('a plan change that restarts nothing for long', () => {
  beforeEach(() => vi.clearAllMocks());

  test('offers no time to pick and sends only the plan', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: settings } as never);
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ClusterPlan projectId="p-1" settings={{ ...settings, planChangeRestarts: false }} busy={false} />
      </QueryClientProvider>,
    );
    await user.click(screen.getByTestId('tier-apply-btn'));
    expect(screen.queryByLabelText('Pick a time')).not.toBeInTheDocument();
    await user.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p-1/tier', { tier: 'STANDARD' }));
  });
});
