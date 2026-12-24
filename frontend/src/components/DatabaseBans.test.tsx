import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { DatabaseBans } from './DatabaseBans';
import { DatabaseAllowList } from './DatabaseAllowList';
import { PublicPortCard } from './PublicPortCard';
import { api } from '../api/client';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), put: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

const BANS_URL = '/projects/p-1/db-endpoint/bans/';

const ban = {
  cidr: '203.0.113.7/32',
  reason: 'manual',
  origin: 'admin',
  note: 'scanner',
  createdBy: 'user-1',
  createdAt: '2026-12-02T10:00:00Z',
  expiresAt: '2026-12-03T10:00:00Z',
  hits: 0,
};

const enforced = { projectId: 'p-1', mode: 'enforced', max: 200, publicEnabled: true, canChange: true, bans: [ban] };

const endpoint = {
  projectId: 'p-1',
  publicOffered: true,
  publicEnabled: true,
  available: true,
  host: 'p-1.db.example.com',
  port: 30001,
  requireTls: true,
  canChange: true,
};

function mockGets(bans: Record<string, unknown> | Error, features: Record<string, boolean> = { dbguard: true }) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features } } as never);
    if (url === BANS_URL) return bans instanceof Error ? Promise.reject(bans) : Promise.resolve({ data: bans } as never);
    if (url === '/projects/p-1/db-endpoint') return Promise.resolve({ data: endpoint } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function wrap(node: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

describe('DatabaseBans', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
    vi.mocked(api.post).mockReset();
    vi.mocked(api.delete).mockReset();
  });

  test('lists each blocked address with its note and says the blocks are enforced', async () => {
    mockGets(enforced);
    wrap(<DatabaseBans projectId="p-1" />);
    const list = await screen.findByTestId('bans-list');
    expect(list).toHaveTextContent('203.0.113.7/32');
    expect(list).toHaveTextContent('scanner');
    expect(screen.getByTestId('bans-state')).toHaveTextContent(/refused at this database's public port/i);
    expect(screen.getByRole('heading', { name: /blocked addresses/i })).toBeInTheDocument();
  });

  test('blocks an address for the chosen time with a note', async () => {
    mockGets({ ...enforced, bans: [] });
    vi.mocked(api.post).mockResolvedValue({ data: enforced } as never);
    wrap(<DatabaseBans projectId="p-1" />);
    await userEvent.type(await screen.findByLabelText('Address to block'), '203.0.113.7');
    await userEvent.selectOptions(screen.getByLabelText('Block for'), '24');
    await userEvent.type(screen.getByLabelText('Note'), 'scanner');
    await userEvent.click(screen.getByTestId('bans-add'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(BANS_URL, { cidr: '203.0.113.7', hours: 24, note: 'scanner' }));
    expect(await screen.findByTestId('bans-list')).toHaveTextContent('203.0.113.7/32');
  });

  test('lifts a block by its address in the query, not in the path', async () => {
    mockGets(enforced);
    vi.mocked(api.delete).mockResolvedValue({ data: { ...enforced, bans: [] } } as never);
    wrap(<DatabaseBans projectId="p-1" />);
    const list = await screen.findByTestId('bans-list');
    await userEvent.click(within(list).getByRole('button', { name: 'Lift 203.0.113.7/32' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(BANS_URL, { params: { cidr: '203.0.113.7/32' } }));
    await waitFor(() => expect(screen.queryByTestId('bans-list')).toBeNull());
  });

  test('says the allow-list wins when the blocks are only stored', async () => {
    mockGets({ ...enforced, mode: 'stored' });
    wrap(<DatabaseBans projectId="p-1" />);
    expect(await screen.findByTestId('bans-state')).toHaveTextContent(/allow-list/i);
    expect(screen.getByTestId('bans-state')).toHaveTextContent(/not applied/i);
  });

  test('with nothing blocked it does not speak of blocks that wait', async () => {
    mockGets({ ...enforced, mode: 'stored', bans: [] });
    wrap(<DatabaseBans projectId="p-1" />);
    const state = await screen.findByTestId('bans-state');
    expect(state).toHaveTextContent(/only its listed addresses/i);
    expect(state).not.toHaveTextContent(/blocks wait|not applied/i);
  });

  test('a single host has no public port to block at and no form', async () => {
    mockGets({ ...enforced, mode: 'host-only', bans: [], singleHost: true, canChange: false });
    wrap(<DatabaseBans projectId="p-1" />);
    expect(await screen.findByTestId('bans-state')).toHaveTextContent(/firewall/i);
    expect(screen.queryByTestId('bans-add')).toBeNull();
  });

  test('someone below Admin sees the blocks but cannot change them', async () => {
    mockGets({ ...enforced, canChange: false });
    wrap(<DatabaseBans projectId="p-1" />);
    expect(await screen.findByTestId('bans-list')).toHaveTextContent('203.0.113.7/32');
    expect(screen.queryByTestId('bans-add')).toBeNull();
    expect(screen.queryByRole('button', { name: /lift/i })).toBeNull();
  });

  test('shows the server reason when a block is refused', async () => {
    mockGets({ ...enforced, bans: [] });
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'invalid blocked address: "10.0.0.0/8" is wider than a ban may be' } } });
    wrap(<DatabaseBans projectId="p-1" />);
    await userEvent.type(await screen.findByLabelText('Address to block'), '10.0.0.0/8');
    await userEvent.click(screen.getByTestId('bans-add'));
    expect(await screen.findByRole('alert')).toHaveTextContent('wider than a ban may be');
  });

  test('a refused block keeps what was typed, so it can be corrected', async () => {
    mockGets({ ...enforced, bans: [] });
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'invalid blocked address' } } });
    wrap(<DatabaseBans projectId="p-1" />);
    await userEvent.type(await screen.findByLabelText('Address to block'), '10.0.0.0/8');
    await userEvent.type(screen.getByLabelText('Note'), 'scanner');
    await userEvent.click(screen.getByTestId('bans-add'));
    await screen.findByRole('alert');
    expect(screen.getByLabelText('Address to block')).toHaveValue('10.0.0.0/8');
    expect(screen.getByLabelText('Note')).toHaveValue('scanner');
  });

  test('a saved block clears the form', async () => {
    mockGets({ ...enforced, bans: [] });
    vi.mocked(api.post).mockResolvedValue({ data: enforced } as never);
    wrap(<DatabaseBans projectId="p-1" />);
    await userEvent.type(await screen.findByLabelText('Address to block'), '203.0.113.7');
    await userEvent.click(screen.getByTestId('bans-add'));
    await screen.findByTestId('bans-list');
    expect(screen.getByLabelText('Address to block')).toHaveValue('');
  });

  test('an empty address is not sent', async () => {
    mockGets({ ...enforced, bans: [] });
    wrap(<DatabaseBans projectId="p-1" />);
    await userEvent.click(await screen.findByTestId('bans-add'));
    expect(api.post).not.toHaveBeenCalled();
  });

  test('says so when the blocks cannot be read', async () => {
    mockGets(new Error('boom'));
    wrap(<DatabaseBans projectId="p-1" />);
    expect(await screen.findByTestId('bans')).toHaveTextContent(/could not be read/i);
  });
});

describe('PublicPortCard with blocked addresses', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
  });

  test('the card is shown beside the port when the feature is on', async () => {
    mockGets(enforced);
    wrap(<PublicPortCard projectId="p-1" status="ACTIVE" />);
    expect(await screen.findByTestId('bans-list')).toHaveTextContent('203.0.113.7/32');
  });

  test('with the feature off the card is absent and nothing is asked for', async () => {
    mockGets(enforced, { dbguard: false });
    wrap(<PublicPortCard projectId="p-1" status="ACTIVE" />);
    // Config and the endpoint have answered once the toggle is there; only then is absence meaningful.
    await waitFor(() => expect(screen.getByTestId('public-port-toggle')).toBeEnabled());
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    expect(screen.queryByTestId('bans')).toBeNull();
    expect(api.get).not.toHaveBeenCalledWith(BANS_URL);
  });
});

describe('the allow-list and the blocked addresses stay in step', () => {
  test('saving the allow-list makes the blocked addresses be read again', async () => {
    const listed = { projectId: 'p-1', access: 'any', sources: [], max: 20, publicEnabled: true, canChange: true, callerAddress: '' };
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: { dbguard: true, dballowlist: true } } } as never);
      if (url === BANS_URL) return Promise.resolve({ data: enforced } as never);
      if (url === '/projects/p-1/db-endpoint/allowed-sources') return Promise.resolve({ data: listed } as never);
      return Promise.resolve({ data: endpoint } as never);
    });
    vi.mocked(api.put).mockResolvedValue({ data: { ...listed, access: 'listed', sources: ['203.0.113.0/24'] } } as never);
    wrap(
      <>
        <DatabaseAllowList projectId="p-1" />
        <DatabaseBans projectId="p-1" />
      </>,
    );
    await screen.findByTestId('bans-list');
    const before = vi.mocked(api.get).mock.calls.filter(([url]) => url === BANS_URL).length;
    await userEvent.click(await screen.findByLabelText(/allow any address/i));
    await userEvent.type(await screen.findByLabelText('Address or range'), '203.0.113.0/24');
    await userEvent.click(screen.getByRole('button', { name: 'Add' }));
    await userEvent.click(screen.getByTestId('allow-list-save'));
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([url]) => url === BANS_URL).length).toBeGreaterThan(before));
  });
});
