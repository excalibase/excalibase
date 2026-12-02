import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { AppDetailRoute, SiteDetailRoute } from './V2ServiceRoutes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('./ContainerDetailPage', () => ({ ContainerDetailPage: () => <p>v1 app page</p> }));
vi.mock('./SiteDetailPage', () => ({ SiteDetailPage: () => <p>v1 site page</p> }));

function Where() {
  const { pathname, search, hash } = useLocation();
  return <p data-testid="where">{pathname + search + hash}</p>;
}

function renderAt(path: string, flag: boolean) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: { studio_v2: flag } } });
    return Promise.resolve({ data: [] });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/project/:projectId/containers/:appId" element={<AppDetailRoute />} />
          <Route path="/project/:projectId/sites/:siteId" element={<SiteDetailRoute />} />
          <Route path="/project/:projectId" element={<Where />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('app and site detail routes', () => {
  beforeEach(() => vi.clearAllMocks());

  test('flag on: an app URL opens the app panel on the services view', async () => {
    renderAt('/project/p1/containers/api', true);
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?service=app%3Aapi');
    expect(screen.queryByText('v1 app page')).toBeNull();
  });

  test('flag on: a site URL opens the site panel on the services view', async () => {
    renderAt('/project/p1/sites/web', true);
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?service=site%3Aweb');
  });

  test('flag on: the link\'s tab and fragment go along to the panel', async () => {
    renderAt('/project/p1/containers/api?tab=deploys#builds', true);
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?service=app%3Aapi&tab=deploys#builds');
  });

  test('flag on: an id the panel cannot name opens the services view with no panel', async () => {
    renderAt('/project/p1/containers/..%2Fx', true);
    expect(await screen.findByTestId('where')).toHaveTextContent(/^\/project\/p1$/);
  });

  test('flag on: a project id with a slash stays one path segment', async () => {
    renderAt('/project/..%2Fadmin/containers/x', true);
    expect(await screen.findByTestId('where')).toHaveTextContent(/^\/project\/\.\.%2Fadmin\?service=app%3Ax$/);
  });

  test('flag off: the v1 app page', async () => {
    renderAt('/project/p1/containers/api', false);
    expect(await screen.findByText('v1 app page')).toBeInTheDocument();
    expect(screen.queryByTestId('where')).toBeNull();
  });

  test('flag off: the v1 site page', async () => {
    renderAt('/project/p1/sites/web', false);
    expect(await screen.findByText('v1 site page')).toBeInTheDocument();
  });
});
