import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ClusterSettingsCard } from './ClusterSettingsCard';
import { ClusterCopies } from './ClusterCopies';
import { api } from '../api/client';
import type { DatabaseInstance } from '../types';
import type { ClusterSettings } from '../api/clusterSettings';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const settings: ClusterSettings = {
  projectId: 'p-1',
  tier: 'STANDARD',
  orgTier: 'STANDARD',
  storageSize: '5Gi',
  storageStart: '5Gi',
  storageLimit: '50Gi',
  storageUsedBytes: 1073741824,
  canChange: true,
  instances: 1,
  maxCopies: 3,
  growRestartsPrimary: false,
  planChangeRestarts: false,
  readLoginOffered: false,
  serverless: false,
  serverlessOffered: false,
  cpu: '0.5',
  memory: '512Mi',
  parameters: {},
  tunableParameters: [],
};

function renderCard(current: ClusterSettings) {
  vi.mocked(api.get).mockResolvedValue({ data: current } as never);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <ClusterSettingsCard project={{ projectId: 'p-1', status: 'ACTIVE' } as DatabaseInstance} />
    </QueryClientProvider>,
  );
}

describe('copies control', () => {
  beforeEach(() => vi.clearAllMocks());

  test('is absent while choosing copies is off', async () => {
    renderCard({ ...settings, maxCopies: 0 });
    // Wait for the settings to load first, or the absence proves nothing.
    expect(await screen.findByText(/disk 5Gi/)).toBeInTheDocument();
    expect(screen.queryByTestId('copies-select')).not.toBeInTheDocument();
    expect(screen.queryByTestId('copies-apply-btn')).not.toBeInTheDocument();
  });

  test('offers one copy up to the plan maximum', async () => {
    renderCard({ ...settings, maxCopies: 2 });
    const select = await screen.findByTestId('copies-select');
    expect(Array.from(select.querySelectorAll('option')).map((option) => option.value)).toEqual([
      '1',
      '2',
    ]);
  });

  test('changes the copies only after confirmation and shows the answer', async () => {
    const user = userEvent.setup();
    vi.mocked(api.put).mockResolvedValueOnce({ data: { ...settings, instances: 3 } } as never);
    renderCard(settings);

    await user.selectOptions(await screen.findByTestId('copies-select'), '3');
    await user.click(screen.getByTestId('copies-apply-btn'));
    expect(api.put).not.toHaveBeenCalled();
    await user.click(await screen.findByTestId('modal-confirm'));

    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/provision/p-1/copies', { copies: 3 }));
    await waitFor(() =>
      expect(screen.getByTestId('cluster-settings-card')).toHaveTextContent('3 instances'),
    );
  });

  test('the confirmation says the primary is not restarted when copies go down', async () => {
    const user = userEvent.setup();
    renderCard({ ...settings, instances: 3 });
    await user.selectOptions(await screen.findByTestId('copies-select'), '1');
    await user.click(screen.getByTestId('copies-apply-btn'));
    expect(await screen.findByText(/The primary keeps running/)).toBeInTheDocument();
    expect(screen.queryByText(/restarts/)).not.toBeInTheDocument();
    expect(screen.queryByText(/20 seconds/)).not.toBeInTheDocument();
  });

  test('growing a database made with the rule says the primary keeps running and does not promise a restart', async () => {
    const user = userEvent.setup();
    renderCard(settings);
    await user.selectOptions(await screen.findByTestId('copies-select'), '3');
    await user.click(screen.getByTestId('copies-apply-btn'));
    expect(await screen.findByText(/The primary keeps running/)).toBeInTheDocument();
    expect(screen.queryByText(/restarts its primary/)).not.toBeInTheDocument();
    expect(screen.queryByText(/10 seconds/)).not.toBeInTheDocument();
  });

  test('growing an older database warns that its first growth restarts the primary once', async () => {
    const user = userEvent.setup();
    renderCard({ ...settings, growRestartsPrimary: true });
    await user.selectOptions(await screen.findByTestId('copies-select'), '2');
    await user.click(screen.getByTestId('copies-apply-btn'));
    expect(await screen.findByText(/restarts its primary once/)).toBeInTheDocument();
    expect(screen.getByText(/for about 10 to 15 seconds/)).toBeInTheDocument();
    expect(screen.queryByText(/The primary keeps running/)).not.toBeInTheDocument();
  });

  test('the older-database warning is not shown for a shrink', async () => {
    const user = userEvent.setup();
    renderCard({ ...settings, instances: 3, growRestartsPrimary: true });
    await user.selectOptions(await screen.findByTestId('copies-select'), '1');
    await user.click(screen.getByTestId('copies-apply-btn'));
    expect(await screen.findByText(/The primary keeps running/)).toBeInTheDocument();
    expect(screen.queryByText(/restarts its primary once/)).not.toBeInTheDocument();
  });

  test('the same count cannot be applied', async () => {
    renderCard(settings);
    expect(await screen.findByTestId('copies-apply-btn')).toBeDisabled();
  });

  test('after a refused change the same count can be sent again, so a read address that did not follow catches up', async () => {
    const user = userEvent.setup();
    vi.mocked(api.put).mockRejectedValueOnce({
      response: { data: { error: 'the read address did not follow; send the same change again' } },
    });
    renderCard({ ...settings, instances: 3 });
    await user.selectOptions(await screen.findByTestId('copies-select'), '2');
    await user.click(screen.getByTestId('copies-apply-btn'));
    await user.click(await screen.findByTestId('modal-confirm'));
    await screen.findByTestId('cluster-settings-error');
    await user.selectOptions(screen.getByTestId('copies-select'), '3');
    expect(screen.getByTestId('copies-apply-btn')).toBeEnabled();
  });

  test('a viewer sees the copies and no control', async () => {
    renderCard({ ...settings, canChange: false });
    expect(await screen.findByTestId('copies-readout')).toHaveTextContent('1 copy');
    expect(screen.queryByTestId('copies-apply-btn')).not.toBeInTheDocument();
  });

  test('shows why the platform refused', async () => {
    const user = userEvent.setup();
    vi.mocked(api.put).mockRejectedValueOnce({
      response: { data: { error: '3 copies need 3 machines; this platform has 1.' } },
    });
    renderCard(settings);
    await user.selectOptions(await screen.findByTestId('copies-select'), '3');
    await user.click(screen.getByTestId('copies-apply-btn'));
    await user.click(await screen.findByTestId('modal-confirm'));
    expect(await screen.findByTestId('cluster-settings-error')).toHaveTextContent(
      '3 copies need 3 machines',
    );
  });
});

describe('ClusterCopies on its own', () => {
  test('renders nothing while choosing copies is off', () => {
    const client = new QueryClient();
    const { container } = render(
      <QueryClientProvider client={client}>
        <ClusterCopies projectId="p-1" settings={{ ...settings, maxCopies: 0 }} busy={false} />
      </QueryClientProvider>,
    );
    expect(container).toBeEmptyDOMElement();
  });
});
