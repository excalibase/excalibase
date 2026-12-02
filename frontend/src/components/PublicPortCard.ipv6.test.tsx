import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PublicPortCard } from './PublicPortCard';
import { api } from '../api/client';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), put: vi.fn() },
}));

const IPV6 = '2001:db8:0:2a:db00::10';
const HOST_PORT = 'p-1.db.example.com:30001';

const open = {
  projectId: 'p-1',
  publicOffered: true,
  publicEnabled: true,
  available: true,
  host: 'p-1.db.example.com',
  port: 30001,
  requireTls: true,
  canChange: true,
  ipv6Address: IPV6,
};

function renderCard(flag: boolean, endpoint: Record<string, unknown> = open) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: { dbipv6: flag } } } as never);
    if (url === '/projects/p-1/db-endpoint') return Promise.resolve({ data: endpoint } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <PublicPortCard projectId="p-1" status="ACTIVE" />
    </QueryClientProvider>,
  );
  return client;
}

// Absence is asserted only once both the config and the endpoint have loaded.
async function loaded(client: QueryClient) {
  expect(await screen.findByTestId('public-port-state')).toHaveTextContent(HOST_PORT);
  await waitFor(() => expect(client.getQueryData(['config'])).toBeDefined());
}

describe('PublicPortCard IPv6 address (EXC-925)', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
  });

  test('shows the database’s own IPv6 address beside the host name while the flag is on', async () => {
    renderCard(true);
    const ipv6 = await screen.findByTestId('public-port-ipv6');
    expect(ipv6).toHaveTextContent(IPV6);
    expect(screen.getByTestId('public-port-state')).toHaveTextContent(HOST_PORT);
  });

  test('shows no IPv6 address while the flag is off, even if the server sent one', async () => {
    const client = renderCard(false);
    await loaded(client);
    expect(screen.queryByTestId('public-port-ipv6')).toBeNull();
    expect(screen.queryByText(IPV6)).toBeNull();
  });

  test('shows nothing for a database that holds no IPv6 address', async () => {
    const { ipv6Address: _none, ...ipv4Only } = open;
    const client = renderCard(true, ipv4Only);
    await loaded(client);
    expect(screen.queryByTestId('public-port-ipv6')).toBeNull();
  });

  test('shows no IPv6 address for a closed port', async () => {
    const client = renderCard(true, { ...open, publicEnabled: false });
    expect(await screen.findByTestId('public-port-state')).toHaveTextContent(/private/i);
    await waitFor(() => expect(client.getQueryData(['config'])).toBeDefined());
    expect(screen.queryByTestId('public-port-ipv6')).toBeNull();
  });
});
