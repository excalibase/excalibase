import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ContainerTemplatesPage } from './ContainerTemplatesPage';
import { api } from '../api/client';
import type { AppTemplate } from '../api/appTemplates';

vi.mock('../hooks/useProjectRole', async (original) => (await import('../test/projectRole')).asOwner(original));

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), put: vi.fn() },
}));

const TOKEN = 'fake-tunnel-token';
const DEPLOY_URL = '/projects/proj-1/app-templates/cloudflare-tunnel/deploy';

// The Cloudflare Tunnel connector as the server lists it (EXC-926).
const tunnel = (): AppTemplate => ({
  id: 'cloudflare-tunnel',
  format: 'excalibase.template/v1',
  name: 'Cloudflare Tunnel connector',
  summary: "Reach this project's database through your own Cloudflare Tunnel, with no public database port.",
  category: 'network',
  license: 'Apache-2.0',
  catalog: true,
  needsPrivateNetwork: false,
  needsDatabase: false,
  inputs: [{ name: 'TUNNEL_TOKEN', label: 'Tunnel token', description: 'The token of a tunnel in your Cloudflare account.' }],
  apps: [{
    name: 'cloudflared', image: 'cloudflare/cloudflared@sha256:55c7', internal: true, internalPorts: [2000], replicas: 1,
    env: [{ name: 'TUNNEL_TOKEN', source: 'input' }],
  }],
  fit: {
    plan: 'FREE', appsNeeded: 1, appsHeld: 0, appsAllowed: 2, diskBytes: 0, diskCapBytes: 1 << 30,
    appCpu: '250m', appMemory: '256Mi', privateNetworkOn: false, canTurnOnPrivateNetwork: false,
    databaseReady: true, refusals: [],
  },
});

function renderPage(templates: AppTemplate[]) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true } } as never);
    if (url === '/projects/proj-1/app-templates/') return Promise.resolve({ data: templates } as never);
    if (url.startsWith('/projects/proj-1/apps/')) return Promise.resolve({ data: [] } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/proj-1/containers/templates']}>
        <Routes>
          <Route path="/project/:projectId/containers/templates" element={<ContainerTemplatesPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => vi.resetAllMocks());

async function openDeploy() {
  renderPage([tunnel()]);
  const card = await screen.findByTestId('template-cloudflare-tunnel');
  await userEvent.click(within(card).getByTestId('template-deploy-cloudflare-tunnel'));
  return card;
}

describe('ContainerTemplatesPage inputs', () => {
  test('the connector card names its category, its typed-in token and its guide', async () => {
    renderPage([tunnel()]);
    const card = await screen.findByTestId('template-cloudflare-tunnel');
    expect(within(card).getByTestId('template-category')).toHaveTextContent('Network');
    expect(within(card).getByTestId('template-guide')).toHaveAttribute('href', expect.stringContaining('cloudflare-tunnel'));
    await userEvent.click(within(card).getByTestId('template-details-cloudflare-tunnel'));
    expect(within(card).getByTestId('template-apps')).toHaveTextContent('typed in by you on deploy, kept as a secret');
  });

  test('the deploy asks for the token as a hidden field and waits until it is filled', async () => {
    const card = await openDeploy();
    const field = within(card).getByLabelText('Tunnel token');
    expect(field).toHaveAttribute('type', 'password');
    expect(field).toHaveAttribute('autocomplete', 'off');
    expect(within(card).getByText('The token of a tunnel in your Cloudflare account.')).toBeInTheDocument();
    const confirm = within(card).getByTestId('template-confirm-cloudflare-tunnel');
    expect(confirm).toBeDisabled();
    await userEvent.type(field, '   ');
    expect(confirm).toBeDisabled();
  });

  test('the token is sent with the deploy and cleared from the page after it', async () => {
    vi.mocked(api.post).mockResolvedValue({
      data: {
        templateId: 'cloudflare-tunnel', privateNetworkTurnedOn: false, acceptedAt: new Date().toISOString(),
        apps: [{ id: 'a1', name: 'cloudflared', deployId: 'd1', deployStatus: 'pending' }],
      },
    } as never);
    const card = await openDeploy();
    await userEvent.type(within(card).getByLabelText('Tunnel token'), TOKEN);
    await userEvent.click(within(card).getByTestId('template-confirm-cloudflare-tunnel'));
    expect(api.post).toHaveBeenCalledWith(DEPLOY_URL, { confirmPrivateNetwork: false, inputs: { TUNNEL_TOKEN: TOKEN } });
    await screen.findByTestId('template-deployed');
    expect(within(card).queryByLabelText('Tunnel token')).toBeNull();
    expect(document.body.innerHTML).not.toContain(TOKEN);
  });

  test('a refused deploy asks for the token again rather than keeping it', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'invalid template input: TUNNEL_TOKEN is required' } } });
    const card = await openDeploy();
    await userEvent.type(within(card).getByLabelText('Tunnel token'), TOKEN);
    await userEvent.click(within(card).getByTestId('template-confirm-cloudflare-tunnel'));
    expect(await within(card).findByRole('alert')).toHaveTextContent('TUNNEL_TOKEN is required');
    await userEvent.click(within(card).getByTestId('template-deploy-cloudflare-tunnel'));
    expect(within(card).getByLabelText('Tunnel token')).toHaveValue('');
  });

  test('cancel forgets what was typed', async () => {
    const card = await openDeploy();
    await userEvent.type(within(card).getByLabelText('Tunnel token'), TOKEN);
    await userEvent.click(within(card).getByRole('button', { name: 'Cancel' }));
    await userEvent.click(within(card).getByTestId('template-deploy-cloudflare-tunnel'));
    expect(within(card).getByLabelText('Tunnel token')).toHaveValue('');
  });
});
