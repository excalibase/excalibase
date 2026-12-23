import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { SshTunnelCard } from './SshTunnelCard';
import { api } from '../../api/client';

vi.mock('../../hooks/useProjectRole', async (original) => (await import('../../test/projectRole')).asOwner(original));

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), put: vi.fn() } }));
const feature = vi.hoisted(() => ({ on: true }));
vi.mock('../../hooks/useDeploymentMode', () => ({ useFeatureEnabled: () => ({ enabled: feature.on, isLoading: false }) }));

const ACCESS = {
  status: 'ready', host: '203.0.113.10', port: 2222, user: 'tunnel', hostKeyFingerprint: 'SHA256:hostfp',
  knownHostsLine: '[203.0.113.10]:2222 ssh-ed25519 AAAA',
  targets: [{ engine: 'postgres', host: 'proj-abcdefghij', port: 5432 }, { engine: 'documentdb', host: 'proj-abcdefghij', port: 10260 }],
};
const ON = { enabled: true, tunnelIgnoresAllowList: false, canChange: true, access: ACCESS };

function reads(state: object) {
  vi.mocked(api.get).mockImplementation((url: string) => Promise.resolve({
    data: url.includes('ssh-tunnel') ? state : { username: 'app', database: 'shop' },
  }) as never);
}

function open() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}><MemoryRouter><SshTunnelCard projectId="proj-abcdefghij" /></MemoryRouter></QueryClientProvider>);
}

describe('SshTunnelCard', () => {
  beforeEach(() => { vi.resetAllMocks(); feature.on = true; });

  test('with the bastion off nothing is shown and nothing is asked', () => {
    feature.on = false;
    const { container } = open();
    expect(container).toBeEmptyDOMElement();
    expect(api.get).not.toHaveBeenCalled();
  });

  test('shows the command for each way in, the settings for GUI tools and the host key', async () => {
    reads(ON);
    open();
    const commands = await screen.findAllByTestId('tunnel-command');
    expect(commands[0]).toHaveTextContent('-L 127.0.0.1:15432:proj-abcdefghij:5432 -p 2222 tunnel@203.0.113.10');
    expect(commands[1]).toHaveTextContent('-L 127.0.0.1:10260:proj-abcdefghij:10260');
    await waitFor(() => expect(screen.getAllByTestId('client-command')[0]).toHaveTextContent('user=app dbname=shop'));
    expect(screen.getByText('SHA256:hostfp')).toBeInTheDocument();
    expect(screen.getByText(/not a shell/i)).toBeInTheDocument();
    expect(screen.getByText(/paused for 15 minutes/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /add your ssh key/i })).toHaveAttribute('href', '/account/ssh-keys');
    expect(screen.getAllByText('SSH host').length).toBeGreaterThan(0);
  });

  test.each([
    ['not_configured', /SSH is not set up/],
    ['unavailable', /cannot be read right now/],
  ])('%s shows no command', async (status, text) => {
    reads({ ...ON, access: { status } });
    open();
    expect(await screen.findByText(text)).toBeInTheDocument();
    expect(screen.queryByTestId('tunnel-command')).not.toBeInTheDocument();
  });

  test('says how soon switching off closes an open tunnel', async () => {
    reads(ON);
    open();
    expect(await screen.findByText(/closes the ones that are open within about 30 seconds/)).toBeInTheDocument();
  });

  test('an admin turns it on, both settings named', async () => {
    reads({ ...ON, enabled: false });
    vi.mocked(api.put).mockResolvedValueOnce({ data: ON } as never);
    const u = userEvent.setup();
    open();
    await u.click(await screen.findByRole('button', { name: 'Turn SSH tunnels on' }));
    expect(api.put).toHaveBeenCalledWith('/projects/proj-abcdefghij/ssh-tunnel/', { enabled: true, tunnelIgnoresAllowList: false });
    expect(await screen.findAllByTestId('tunnel-command')).toHaveLength(2);
  });

  test('someone who may not change it sees no switch', async () => {
    reads({ ...ON, enabled: false, canChange: false });
    open();
    expect(await screen.findByText(/only a project admin can turn/i)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /turn ssh tunnels/i })).not.toBeInTheDocument();
    expect(screen.queryByTestId('tunnel-command')).not.toBeInTheDocument();
  });

  test('a refused change says why', async () => {
    reads({ ...ON, enabled: false });
    vi.mocked(api.put).mockRejectedValueOnce({ response: { status: 403, data: { error: 'platform staff can only turn them off' } } });
    const u = userEvent.setup();
    open();
    await u.click(await screen.findByRole('button', { name: 'Turn SSH tunnels on' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('platform staff can only turn them off');
  });

  test('a role that may not read the switch sees nothing', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 403, data: {} } });
    const { container } = open();
    await waitFor(() => expect(api.get).toHaveBeenCalled());
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });
});
