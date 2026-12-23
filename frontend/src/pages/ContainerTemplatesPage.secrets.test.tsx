import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ContainerTemplatesPage } from './ContainerTemplatesPage';
import { api } from '../api/client';
import { useHeldSecret } from '../stores/held-secret';
import type { AppTemplate } from '../api/appTemplates';

vi.mock('../hooks/useProjectRole', async (original) => (await import('../test/projectRole')).asOwner(original));

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), put: vi.fn() } }));

const fit = { plan: 'FREE', appsNeeded: 1, appsHeld: 0, appsAllowed: 2, diskBytes: 0, diskCapBytes: 0, appCpu: '250m', appMemory: '256Mi', privateNetworkOn: true, canTurnOnPrivateNetwork: true, databaseReady: true, refusals: [] };
const template = (showOnce: boolean): AppTemplate => ({
  id: 'valkey', format: 'excalibase.template/v1', name: 'Valkey', summary: 'A cache.', category: 'cache', catalog: true, needsPrivateNetwork: false, needsDatabase: false,
  apps: [{ name: 'valkey', image: 'valkey@sha256:2d04', internal: true, internalPorts: [6379], replicas: 1, env: [{ name: 'VALKEY_URL', source: 'app', showOnce }] }],
  fit,
}) as AppTemplate;

function mount(t: AppTemplate) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true } } as never);
    if (url === '/projects/p1/app-templates/') return Promise.resolve({ data: [t] } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/project/p1/containers/templates']}>
        <Routes><Route path="/project/:projectId/containers/templates" element={<ContainerTemplatesPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const SECRET = 'redis://:generated@valkey:6379/0';
const deployed = { data: { templateId: 'valkey', privateNetworkTurnedOn: false, acceptedAt: new Date().toISOString(), apps: [{ id: 'a1', name: 'valkey', deployId: 'd1', deployStatus: 'pending' }], credentials: [{ app: 'valkey', name: 'VALKEY_URL', value: SECRET }] } };

const startDeploy = async () => {
  await userEvent.click(await screen.findByTestId('template-deploy-valkey'));
  await userEvent.click(screen.getByTestId('template-confirm-valkey'));
};

describe('template credentials are shown once and held', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
    vi.mocked(api.post).mockReset();
    useHeldSecret.setState({ holders: [] });
  });

  test('held from the click while the request is out, and while the values are on screen', async () => {
    let answer: (value: unknown) => void = () => undefined;
    vi.mocked(api.post).mockReturnValue(new Promise((resolve) => { answer = resolve; }) as never);
    mount(template(true));
    await startDeploy();
    await waitFor(() => expect(useHeldSecret.getState().holders).toContain('template-credentials'));
    answer(deployed);
    expect(await screen.findByTestId('template-credentials')).toHaveTextContent(SECRET);
    expect(useHeldSecret.getState().holders).toContain('template-credentials');
  });

  test('"I have saved these" removes the values and releases the hold', async () => {
    vi.mocked(api.post).mockResolvedValue(deployed as never);
    mount(template(true));
    await startDeploy();
    await screen.findByTestId('template-credentials');
    await userEvent.click(screen.getByRole('button', { name: 'I have saved these' }));
    expect(screen.queryByText(SECRET)).not.toBeInTheDocument();
    expect(useHeldSecret.getState().holders).not.toContain('template-credentials');
    expect(screen.getByTestId('template-deployed')).toBeInTheDocument();
  });

  test('a template that shows nothing is never held', async () => {
    let answer: (value: unknown) => void = () => undefined;
    vi.mocked(api.post).mockReturnValue(new Promise((resolve) => { answer = resolve; }) as never);
    mount(template(false));
    await startDeploy();
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(useHeldSecret.getState().holders).toEqual([]);
    answer({ data: { ...deployed.data, credentials: [] } });
    await screen.findByTestId('template-deployed');
    expect(useHeldSecret.getState().holders).toEqual([]);
  });
});
