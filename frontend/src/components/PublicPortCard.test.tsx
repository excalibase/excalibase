import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PublicPortCard } from './PublicPortCard';
import { api } from '../api/client';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), put: vi.fn() },
}));

const closed = {
  projectId: 'p-1',
  publicOffered: true,
  publicEnabled: false,
  available: false,
  host: '',
  port: 0,
  requireTls: true,
  canChange: true,
};
const open = {
  ...closed,
  publicEnabled: true,
  available: true,
  host: 'p-1.db.example.com',
  port: 30001,
};

function renderCard(endpoint: Record<string, unknown> | Error, status = 'ACTIVE') {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/projects/p-1/db-endpoint') {
      return endpoint instanceof Error
        ? Promise.reject(endpoint)
        : Promise.resolve({ data: endpoint } as never);
    }
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <PublicPortCard projectId="p-1" status={status} />
    </QueryClientProvider>,
  );
  return client;
}

describe('PublicPortCard', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
    vi.mocked(api.put).mockReset();
  });

  test('a closed port is presented as the deliberate private default and can be opened', async () => {
    vi.mocked(api.put).mockResolvedValue({ data: open } as never);
    renderCard(closed);
    expect(await screen.findByTestId('public-port-state')).toHaveTextContent(/private/i);
    expect(screen.getByTestId('public-port-card')).toHaveTextContent(/default/i);
    await userEvent.click(screen.getByTestId('public-port-toggle'));
    await userEvent.click(screen.getByTestId('public-port-confirm'));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/projects/p-1/db-endpoint', { publicEnabled: true }),
    );
    expect(await screen.findByTestId('public-port-just-opened')).toHaveTextContent(/up to 30 seconds/);
  });

  test('an open port shows its address and can be closed', async () => {
    vi.mocked(api.put).mockResolvedValue({ data: closed } as never);
    renderCard(open);
    expect(await screen.findByTestId('public-port-state')).toHaveTextContent(
      'p-1.db.example.com:30001',
    );
    expect(screen.queryByTestId('public-port-just-opened')).toBeNull();
    await userEvent.click(screen.getByTestId('public-port-toggle'));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/projects/p-1/db-endpoint', { publicEnabled: false }),
    );
    expect(screen.queryByTestId('public-port-just-opened')).toBeNull();
  });

  test('shows the control plane reason when a change is refused', async () => {
    vi.mocked(api.put).mockRejectedValue({
      response: { status: 403, data: { error: 'admin role required' } },
    });
    renderCard(closed);
    await userEvent.click(await screen.findByTestId('public-port-toggle'));
    await userEvent.click(screen.getByTestId('public-port-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent('admin role required');
    expect(screen.queryByTestId('public-port-just-opened')).toBeNull();
  });

  test.each([
    [403, 'This organisation is suspended. Contact support.'],
    [503, "the organisation's standing could not be checked; try again"],
    [503, "the project's database is being restored; open the public port again when the restore has finished"],
  ])('a port the service refuses (%i) shows what to do', async (status, sentence) => {
    vi.mocked(api.put).mockRejectedValue({ response: { status, data: { error: sentence } } });
    renderCard(closed);
    await userEvent.click(await screen.findByTestId('public-port-toggle'));
    await userEvent.click(screen.getByTestId('public-port-confirm'));
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(sentence);
    expect(alert).not.toHaveTextContent(/server hit an error/);
  });

  test('says so when the installation offers no public ports', async () => {
    renderCard(
      Object.assign(new Error('503'), {
        response: { status: 503, data: { error: 'database endpoint is not configured' } },
      }),
    );
    expect(await screen.findByTestId('public-port-unavailable')).toBeInTheDocument();
    expect(screen.queryByTestId('public-port-toggle')).toBeNull();
  });

  test('a break is said in the server words, not as "not offered", and the card is right again after it', async () => {
    const words = 'the connection to the database was lost; try again';
    const client = renderCard(Object.assign(new Error('503'), { response: { status: 503, data: { error: words } } }));
    expect(await screen.findByTestId('public-port-unavailable')).toHaveTextContent(words);
    expect(screen.queryByText(/not offered/)).toBeNull();

    vi.mocked(api.get).mockImplementation((url) => url === '/projects/p-1/db-endpoint' ? Promise.resolve({ data: closed }) as never : Promise.reject(new Error(url)));
    await client.invalidateQueries();

    expect(await screen.findByTestId('public-port-state')).toHaveTextContent(/private/i);
    expect(screen.queryByTestId('public-port-unavailable')).toBeNull();
  });

  test('a 503 without words is a failed read too', async () => {
    renderCard(Object.assign(new Error('503'), { response: { status: 503 } }));
    expect(await screen.findByTestId('public-port-unavailable')).toHaveTextContent('The public port could not be read: the server hit an error. Try again in a moment.');
  });

  test('says so, with no control, when the endpoint reports public ports are not offered', async () => {
    renderCard({ ...closed, publicOffered: false });
    expect(await screen.findByTestId('public-port-unavailable')).toHaveTextContent(
      /public database ports are not offered here/i,
    );
    expect(screen.queryByTestId('public-port-toggle')).toBeNull();
    expect(screen.queryByTestId('public-port-state')).toBeNull();
  });

  test('a project that is not active cannot change its port', async () => {
    renderCard(closed, 'PAUSED');
    expect(await screen.findByTestId('public-port-toggle')).toBeDisabled();
    expect(screen.getByTestId('public-port-card')).toHaveTextContent(/must be active/i);
  });

  test('a caller who may not change the port sees its state but no control', async () => {
    renderCard({ ...open, canChange: false });
    expect(await screen.findByTestId('public-port-state')).toHaveTextContent('p-1.db.example.com:30001');
    expect(screen.queryByTestId('public-port-toggle')).toBeNull();
    expect(screen.getByTestId('public-port-card')).toHaveTextContent(/org admin/i);
  });

  test('a caller the server does not vouch for sees no control', async () => {
    const { canChange: _omitted, ...unknown } = closed;
    renderCard(unknown);
    expect(await screen.findByTestId('public-port-state')).toHaveTextContent(/private/i);
    expect(screen.queryByTestId('public-port-toggle')).toBeNull();
  });

  // EXC-576: a single host publishes the port itself, on its own loopback.
  test('a single host shows its loopback port and the SSH tunnel, with nothing to toggle', async () => {
    renderCard({ ...open, singleHost: true, host: '127.0.0.1', port: 32801, canChange: false });
    expect(await screen.findByTestId('public-port-state')).toHaveTextContent('127.0.0.1:32801');
    expect(screen.getByTestId('conn-ssh-tunnel')).toHaveTextContent('ssh -N -L 32801:127.0.0.1:32801');
    expect(screen.queryByTestId('public-port-toggle')).toBeNull();
    expect(screen.queryByTestId('public-port-admin-only')).toBeNull();
  });
});
