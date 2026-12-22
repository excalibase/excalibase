import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ClusterSettingsCard } from './ClusterSettingsCard';
import { api } from '../api/client';
import type { DatabaseInstance } from '../types';
import type { ClusterSettings } from '../api/clusterSettings';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const settings: ClusterSettings = {
  projectId: 'p-1', tier: 'FREE', orgTier: 'FREE', storageSize: '5Gi', storageStart: '5Gi', storageLimit: '5Gi',
  storageUsedBytes: 1073741824, canChange: true, instances: 1, maxCopies: 0, growRestartsPrimary: false,
  planChangeRestarts: false, readLoginOffered: false,
  serverless: true, serverlessOffered: true, cpu: '0.5', memory: '512Mi', parameters: {}, tunableParameters: [],
};

function renderCard(current: ClusterSettings) {
  vi.mocked(api.get).mockResolvedValue({ data: current } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ClusterSettingsCard project={{ projectId: 'p-1', status: 'ACTIVE' } as DatabaseInstance} />
    </QueryClientProvider>,
  );
}

describe('serverless control', () => {
  beforeEach(() => vi.clearAllMocks());

  test('is absent where serverless is not offered', async () => {
    renderCard({ ...settings, serverlessOffered: false });
    // Wait for the settings to load first, or the absence proves nothing.
    expect(await screen.findByText(/disk 5Gi/)).toBeInTheDocument();
    expect(screen.queryByTestId('serverless-card')).not.toBeInTheDocument();
    expect(screen.queryByTestId('serverless-experimental-badge')).not.toBeInTheDocument();
  });

  test('marks serverless as experimental, whichever mode the database is in', async () => {
    renderCard(settings);
    expect(await screen.findByTestId('serverless-experimental-badge')).toHaveTextContent('Experimental');
    expect(screen.getByTestId('serverless-experimental-note')).toHaveTextContent(/Experimental: a sleeping database/);
  });

  test('shows the badge on an always-on database too, where the switch to serverless is offered', async () => {
    renderCard({ ...settings, serverless: false });
    expect(await screen.findByTestId('serverless-experimental-badge')).toBeInTheDocument();
  });

  test('says which mode the database is in and that the price is the same', async () => {
    renderCard(settings);
    expect(await screen.findByTestId('serverless-readout')).toHaveTextContent(/Serverless.*price is the same/);
  });

  test('switches to always-on and shows the answer', async () => {
    const user = userEvent.setup();
    vi.mocked(api.put).mockResolvedValueOnce({ data: { ...settings, serverless: false } } as never);
    renderCard(settings);
    await user.click(await screen.findByTestId('serverless-switch-btn'));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/provision/p-1/serverless', { serverless: false }));
    await waitFor(() => expect(screen.getByTestId('serverless-readout')).toHaveTextContent(/Always-on/));
  });

  test('a member who cannot change settings sees the mode but no button', async () => {
    renderCard({ ...settings, canChange: false });
    expect(await screen.findByTestId('serverless-readout')).toBeInTheDocument();
    expect(screen.queryByTestId('serverless-switch-btn')).not.toBeInTheDocument();
  });

  test('shows the control plane reason when the switch is refused', async () => {
    const user = userEvent.setup();
    vi.mocked(api.put).mockRejectedValueOnce({ response: { data: { error: 'the database disk is busy; try again' } } });
    renderCard({ ...settings, serverless: false });
    await user.click(await screen.findByTestId('serverless-switch-btn'));
    expect(await screen.findByTestId('serverless-error')).toHaveTextContent('the database disk is busy');
  });
});
