import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from '../api/client';
import { ContainersPage } from './ContainersPage';
import { SitesPage } from './SitesPage';
import { ContainerTemplatesPage } from './ContainerTemplatesPage';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn() } }));

const config = { data: { deploymentMode: 'cloud', appHosting: true, sites: true } };
const refusal = (message: string) => Object.assign(new Error('x'), { isAxiosError: true, response: { status: 500, data: { error: message } } });

function mount(path: string, element: React.ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}><Routes><Route path="/project/:projectId/*" element={element} /></Routes></MemoryRouter>
    </QueryClientProvider>,
  );
}

// First read fails, the next works: Try again must read again and show the list.
function failOnceThen(url: string, ok: unknown, message: string) {
  let failed = false;
  vi.mocked(api.get).mockImplementation((url0: string) => {
    const u = String(url0);
    if (u === '/config') return Promise.resolve(config as never);
    if (u === '/projects/p1/registry-credentials/') return Promise.resolve({ data: [] } as never);
    if (u === '/projects/p1/sites/limits') return Promise.resolve({ data: { maxSites: 3, maxDeployBytes: 1048576, maxFiles: 10, maxFileBytes: 1048576, maxDeploysPerHour: 5 } } as never);
    if (u.startsWith('/projects/p1/apps/a1/deploys')) return Promise.resolve({ data: [] } as never);
    if (u === url) {
      if (!failed) { failed = true; return Promise.reject(refusal(message)); }
      return Promise.resolve({ data: ok } as never);
    }
    return Promise.reject(new Error(`unexpected GET ${u}`));
  });
}

describe('the list pages say what happened when a read fails', () => {
  beforeEach(() => { vi.mocked(api.get).mockReset(); });

  test('containers: the server reason, the data is safe, and Try again reads again', async () => {
    failOnceThen('/projects/p1/apps/', [{ id: 'a1', projectId: 'p1', name: 'web', image: 'img', env: [], port: 80, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' }], 'registry is down');
    mount('/project/p1/containers', <ContainersPage />);
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('registry is down');
    expect(screen.queryByTestId('containers-empty')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByTestId('container-row-a1')).toBeInTheDocument();
  });

  test('containers: loading is an announced status, not an empty list', async () => {
    vi.mocked(api.get).mockImplementation((u: string) => (u === '/config' ? Promise.resolve(config as never) : new Promise(() => undefined)));
    mount('/project/p1/containers', <ContainersPage />);
    expect(await screen.findByRole('status', { name: 'Loading' })).toBeInTheDocument();
    expect(screen.queryByTestId('containers-empty')).not.toBeInTheDocument();
  });

  test('sites: the server reason and Try again', async () => {
    failOnceThen('/projects/p1/sites/', [{ id: 's1', projectId: 'p1', name: 'marketing', url: 'https://m.example.test', createdAt: '2026-12-01T00:00:00Z' }], 'sites are down');
    mount('/project/p1/sites', <SitesPage />);
    expect(await screen.findByRole('alert')).toHaveTextContent('sites are down');
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByTestId('site-row-s1')).toBeInTheDocument();
  });

  test('templates: the server reason and Try again', async () => {
    failOnceThen('/projects/p1/app-templates/', [], 'catalog is down');
    mount('/project/p1/containers/templates', <ContainerTemplatesPage />);
    expect(await screen.findByRole('alert')).toHaveTextContent('catalog is down');
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByTestId('templates-list')).toBeInTheDocument();
  });
});
