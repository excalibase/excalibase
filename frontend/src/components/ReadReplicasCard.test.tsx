import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ReadReplicasCard } from './ReadReplicasCard';
import { api } from '../api/client';
import replicaList from '../test/fixtures/replica-list.json';
import promotionAnswers from '../test/fixtures/replica-promotion.json';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

let canAdmin = true;
vi.mock('../hooks/useProjectRole', () => ({
  useProjectRole: () => ({ role: 'admin', canDevelop: true, canAdmin, isLoading: false, failed: false }),
}));

const URL = '/provision/p-1/replicas/';

const running = { projectId: 'r-1', projectName: 'reports', status: 'ACTIVE', lag: { streaming: true, bytes: 2048, seconds: 1.5 } };
const building = { projectId: 'r-2', projectName: 'analytics', status: 'PROVISIONING' };

// What the promotion status route answers next; set by a test, read by the mocked client.
let promotionStatus: unknown = null;

function renderCard(listed: unknown[] | Error, { featureOn = true } = {}) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url.endsWith('/promotion')) {
      return promotionStatus instanceof Error ? Promise.reject(promotionStatus) : Promise.resolve({ data: promotionStatus } as never);
    }
    if (url === '/config') {
      return Promise.resolve({ data: { deploymentMode: 'cloud', features: { readreplicas: featureOn } } } as never);
    }
    if (url === URL) return listed instanceof Error ? Promise.reject(listed) : Promise.resolve({ data: { replicas: listed } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ReadReplicasCard projectId="p-1" />
    </QueryClientProvider>,
  );
}

describe('ReadReplicasCard', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
    vi.mocked(api.post).mockReset();
    canAdmin = true;
    promotionStatus = null;
  });

  test('hidden and never asks the server while the flag is off', async () => {
    renderCard([running], { featureOn: false });
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    expect(screen.queryByTestId('read-replicas-card')).not.toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalledWith(URL);
  });

  test('hidden when the database has no replica', async () => {
    renderCard([]);
    await waitFor(() => expect(api.get).toHaveBeenCalledWith(URL));
    expect(screen.queryByTestId('read-replicas-card')).not.toBeInTheDocument();
  });

  // The list is what the route writes (the Go handler test pins the same file), not a shape made up here.
  test('reads the list exactly as the server writes it', async () => {
    renderCard(replicaList.replicas);
    expect(await screen.findByTestId('replica-lag-proj-rep00001')).toHaveTextContent('10 bytes and 1.5 s behind');
    expect(screen.getByTestId('replica-lag-proj-rep00002')).toHaveTextContent('being built');
  });

  test('shows the lag of a running replica and says a building one is being built', async () => {
    renderCard([running, building]);
    expect(await screen.findByTestId('replica-lag-r-1')).toHaveTextContent('2,048 bytes and 1.5 s behind');
    expect(screen.getByTestId('replica-lag-r-2')).toHaveTextContent('being built');
    expect(screen.getByTestId('replica-promote-r-2')).toBeDisabled();
  });

  test('says caught up, not receiving and unknown apart', async () => {
    renderCard([
      { ...running, projectId: 'a', lag: { streaming: true, bytes: 0, seconds: 0 } },
      { ...running, projectId: 'b', lag: { streaming: false, bytes: 0, seconds: 0 } },
      { ...running, projectId: 'c', lag: undefined },
    ]);
    expect(await screen.findByTestId('replica-lag-a')).toHaveTextContent('caught up');
    expect(screen.getByTestId('replica-lag-b')).toHaveTextContent('not receiving changes');
    expect(screen.getByTestId('replica-lag-c')).toHaveTextContent('lag unknown');
  });

  test('promotes only after a confirm that says it is one way, naming the replica', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: promotionAnswers.accepted } as never);
    promotionStatus = promotionAnswers.running;
    renderCard([running]);
    await userEvent.click(await screen.findByTestId('replica-promote-r-1'));
    expect(api.post).not.toHaveBeenCalled();
    expect(await screen.findByText(/Promoting is one way/)).toBeInTheDocument();
    await userEvent.type(screen.getByRole('textbox'), 'reports');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Promote' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p-1/replicas/r-1/promote'));
  });

  test('shows the server refusal', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'replica is not ready' } }, isAxiosError: true });
    renderCard([running]);
    await userEvent.click(await screen.findByTestId('replica-promote-r-1'));
    await userEvent.type(screen.getByRole('textbox'), 'reports');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Promote' }));
    expect(await screen.findByTestId('replica-promote-error-r-1')).toHaveTextContent(/not ready/);
  });

  test('a viewer or developer sees the lag but no promote button', async () => {
    canAdmin = false;
    renderCard([running]);
    expect(await screen.findByTestId('replica-lag-r-1')).toBeInTheDocument();
    expect(screen.queryByTestId('replica-promote-r-1')).not.toBeInTheDocument();
  });

  async function promoteFirst() {
    await userEvent.click(await screen.findByTestId('replica-promote-r-1'));
    await userEvent.type(screen.getByRole('textbox'), 'reports');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Promote' }));
  }

  // The answers are what the Go handlers write (their tests pin the same file), not shapes made up here.
  test('shows a promotion that is running and keeps the button off until it settles', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: promotionAnswers.accepted } as never);
    promotionStatus = promotionAnswers.running;
    renderCard([running]);
    await promoteFirst();
    expect(await screen.findByTestId('replica-promoting-r-1')).toBeInTheDocument();
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/provision/p-1/replicas/r-1/promotion'));
    expect(screen.getByTestId('replica-promote-r-1')).toBeDisabled();
  });

  test('a failed promotion shows the safe message and can be asked again', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: promotionAnswers.accepted } as never);
    promotionStatus = promotionAnswers.failed;
    renderCard([running]);
    await promoteFirst();
    expect(await screen.findByTestId('replica-promote-failed-r-1')).toHaveTextContent(promotionAnswers.failed.message);
    expect(screen.queryByTestId('replica-promoting-r-1')).not.toBeInTheDocument();
    expect(screen.getByTestId('replica-promote-r-1')).toBeEnabled();
  });

  test('a finished promotion refreshes the replica list', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: promotionAnswers.accepted } as never);
    promotionStatus = promotionAnswers.done;
    renderCard([running]);
    await promoteFirst();
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([url]) => url === URL).length).toBeGreaterThan(1));
    expect(screen.queryByTestId('replica-promoting-r-1')).not.toBeInTheDocument();
  });

  test('asking again after a failure starts from a clean status', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: promotionAnswers.accepted } as never);
    promotionStatus = promotionAnswers.failed;
    renderCard([running]);
    await promoteFirst();
    expect(await screen.findByTestId('replica-promote-failed-r-1')).toBeInTheDocument();
    vi.mocked(api.post).mockReturnValue(new Promise(() => undefined) as never);
    await userEvent.click(screen.getByTestId('replica-promote-r-1'));
    await userEvent.type(screen.getByRole('textbox'), 'reports');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Promote' }));
    expect(await screen.findByTestId('replica-promoting-r-1')).toBeInTheDocument();
    expect(screen.queryByTestId('replica-promote-failed-r-1')).not.toBeInTheDocument();
  });

  test('shows a promotion that is running after the page was reloaded', async () => {
    promotionStatus = promotionAnswers.running;
    renderCard(replicaList.replicas);
    expect(await screen.findByTestId('replica-promoting-proj-rep00003')).toBeInTheDocument();
    expect(screen.queryByTestId('replica-promoting-proj-rep00001')).not.toBeInTheDocument();
    expect(screen.getByTestId('replica-promote-proj-rep00003')).toBeDisabled();
  });

  test('offers Promote again while the promotion is pending, with nobody running it', async () => {
    promotionStatus = promotionAnswers.pending;
    renderCard(replicaList.replicas);
    expect(await screen.findByTestId('replica-pending-proj-rep00003')).toBeInTheDocument();
    expect(screen.getByTestId('replica-promote-proj-rep00003')).toBeEnabled();
  });

  test('says the failure once', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: promotionAnswers.accepted } as never);
    promotionStatus = promotionAnswers.failed;
    renderCard([running]);
    await promoteFirst();
    const failure = await screen.findByTestId('replica-promote-failed-r-1');
    expect(failure.textContent?.match(/promote (it )?again/gi)).toHaveLength(1);
  });

  test('a promotion whose status cannot be read stops showing as running', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: promotionAnswers.accepted } as never);
    promotionStatus = new Error('404');
    renderCard([running]);
    await promoteFirst();
    await waitFor(() => expect(screen.queryByTestId('replica-promoting-r-1')).not.toBeInTheDocument());
    expect(screen.getByTestId('replica-promote-r-1')).toBeEnabled();
  });
});
