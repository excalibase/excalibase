import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider, focusManager } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ContainersPage } from './ContainersPage';
import { api } from '../api/client';
import type { App, Deploy } from '../api/apps';

vi.mock('../hooks/useProjectRole', async (original) => (await import('../test/projectRole')).asOwner(original));

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), patch: vi.fn() },
}));

const app: App = {
  id: 'app-1',
  projectId: 'proj-1',
  name: 'web',
  image: 'ghcr.io/acme/web:1.4.0',
  env: [],
  port: 8080,
  replicas: 1,
  tier: 'STANDARD',
  status: 'PROVISIONING',
  version: 2,
  createdAt: '2026-09-20T10:00:00Z',
  updatedAt: '2026-09-20T10:00:00Z',
};

const deploy = (overrides: Partial<Deploy>): Deploy => ({
  id: 'dep-1',
  appId: 'app-1',
  projectId: 'proj-1',
  revision: 1,
  image: app.image,
  status: 'succeeded',
  createdBy: 'user-1',
  createdAt: '2026-09-21T10:00:00Z',
  ...overrides,
});

function renderPage({
  appHosting = true,
  apps = [app],
  deploys = [deploy({})],
  certificate,
}: { appHosting?: boolean; apps?: App[]; deploys?: Deploy[]; certificate?: { status: string } } = {}) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config')
      return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting, customDomains: certificate !== undefined } } as never);
    if (url === '/projects/proj-1/apps/') return Promise.resolve({ data: apps } as never);
    if (url === '/projects/proj-1/apps/app-1/certificate') return Promise.resolve({ data: certificate } as never);
    if (url === '/projects/proj-1/registry-credentials/')
      return Promise.resolve({ data: [] } as never);
    if (url.startsWith('/projects/proj-1/apps/app-1/deploys'))
      return Promise.resolve({ data: deploys } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/proj-1/containers']}>
        <Routes>
          <Route path="/project/:projectId/containers" element={<ContainersPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('ContainersPage', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
  });

  test('the page is marked Alpha with the sentence', async () => {
    renderPage();
    expect(await screen.findByRole('heading', { level: 1, name: 'Containers' })).toBeInTheDocument();
    expect(screen.getByText('Alpha')).toBeVisible();
    expect(screen.getByRole('note')).toHaveTextContent('Apps are in alpha, an early stage: things can change or stop working for a while, so do not run anything important on them yet.');
  });

  test('offers the templates gallery beside a new container', async () => {
    renderPage();
    expect(await screen.findByTestId('containers-templates')).toHaveAttribute(
      'href',
      '/project/proj-1/containers/templates',
    );
  });

  test('lists each container with its status, image and last deploy', async () => {
    renderPage();
    const row = await screen.findByTestId('container-row-app-1');
    expect(row).toHaveTextContent('web');
    expect(row).toHaveTextContent('ghcr.io/acme/web:1.4.0');
    expect(await screen.findByTestId('container-status-app-1')).toHaveTextContent('Running');
    expect(screen.getByTestId('container-last-deploy-app-1')).toHaveTextContent('Revision 1');
  });

  test('an app whose certificate is being issued shows its address as text with the reason, not as a link', async () => {
    const url = 'https://web-1.apps.example.com';
    renderPage({ apps: [{ ...app, url }], certificate: { status: 'issuing' } });
    expect(await screen.findByTestId('address-issuing')).toHaveTextContent('Certificate being issued');
    expect(screen.queryByRole('link', { name: url })).not.toBeInTheDocument();
  });

  test('once the certificate is active the address is a link', async () => {
    const url = 'https://web-1.apps.example.com';
    renderPage({ apps: [{ ...app, url }], certificate: { status: 'active' } });
    expect(await screen.findByRole('link', { name: url })).toHaveAttribute('href', url);
    expect(screen.queryByTestId('address-issuing')).not.toBeInTheDocument();
  });

  test('a container that keeps restarting says so beside its status (EXC-651)', async () => {
    renderPage({ apps: [{ ...app, status: 'ACTIVE', restarts: { count: 2, lastReason: 'OOMKilled', lastExitCode: 137 } }] });
    expect(await screen.findByTestId('container-restarts-app-1')).toHaveTextContent('2 restarts · out of memory');
  });

  test('a container that never restarted shows no restart badge', async () => {
    renderPage({ apps: [{ ...app, restarts: { count: 0 } }] });
    await screen.findByTestId('container-status-app-1');
    expect(screen.queryByTestId('container-restarts-app-1')).not.toBeInTheDocument();
  });

  test('shows the public URL when the API returns one', async () => {
    renderPage({ apps: [{ ...app, url: 'https://web.proj-1.example.dev' }] });
    const link = await screen.findByRole('link', { name: 'https://web.proj-1.example.dev' });
    expect(link).toHaveAttribute('href', 'https://web.proj-1.example.dev');
  });

  test('says the container was never deployed when there is no deploy yet', async () => {
    renderPage({ deploys: [] });
    expect(await screen.findByTestId('container-status-app-1')).toHaveTextContent('Not deployed');
    expect(screen.getByTestId('container-last-deploy-app-1')).toHaveTextContent('Never deployed');
  });

  test('reports a failed last deploy as the status', async () => {
    renderPage({
      deploys: [
        deploy({ status: 'failed', failureReason: 'app rollout: web ImagePullBackOff: x' }),
      ],
    });
    expect(await screen.findByTestId('container-status-app-1')).toHaveTextContent('Failed');
  });

  test('explains what a container is when the project has none', async () => {
    renderPage({ apps: [] });
    expect(await screen.findByTestId('containers-empty')).toHaveTextContent(
      /runs your own container image/i,
    );
    expect(screen.getByRole('link', { name: /new container/i })).toHaveAttribute(
      'href',
      '/project/proj-1/containers/new',
    );
  });

  test('never calls the apps API when the server has hosting off', async () => {
    renderPage({ appHosting: false });
    expect(await screen.findByTestId('containers-unavailable')).toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalledWith('/projects/proj-1/apps/');
  });
});

describe('ContainersPage while a retry is paused', () => {
  afterEach(() => focusManager.setFocused(undefined));

  test('a paused retry is not mistaken for a project with no containers', async () => {
    focusManager.setFocused(false);
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/config')
        return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true } } as never);
      if (url === '/projects/proj-1/registry-credentials/') return Promise.resolve({ data: [] } as never);
      return Promise.reject(new Error('network down'));
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: 1, retryDelay: 0 } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/project/proj-1/containers']}>
          <Routes>
            <Route path="/project/:projectId/containers" element={<ContainersPage />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects/proj-1/apps/'));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.queryByTestId('containers-empty')).toBeNull();
  });
});
