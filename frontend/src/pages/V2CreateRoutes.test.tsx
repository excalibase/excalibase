import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { AddDatabaseRoute, NewContainerRoute, NewProjectRoute, NewSiteRoute } from './V2CreateRoutes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const Landing = () => <output data-testid="landing">{useLocation().pathname + useLocation().search}</output>;

function renderAt(path: string) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', sites: true, appHosting: true, features: {} } };
    if (url === '/provision/p1') return { data: { projectId: 'p1', orgId: 'o1', noDatabase: true, canAddDatabase: true } };
    if (url === '/postgres/catalog') return { data: { documentDbRef: 'x', majors: [{ major: '16', available: true, documentDb: true }] } };
    if (url === '/orgs') return { data: [{ id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u1', role: 'developer' }] };
    return { data: [] };
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/project/:projectId" element={<Landing />} />
          <Route path="/provision" element={<NewProjectRoute />} />
          <Route path="/project/:projectId/database/add" element={<AddDatabaseRoute />} />
          <Route path="/project/:projectId/containers/new" element={<NewContainerRoute />} />
          <Route path="/project/:projectId/sites/new" element={<NewSiteRoute />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// The page's own file is loaded before the wait for its heading starts. Loading it (its first compile) is part of
// the test's time, not of findBy's: on a busy machine it alone took longer than one wait.
const CASES: [string, string, () => Promise<unknown>][] = [
  ['/provision', 'New project', () => import('../components/create/v2/NewProjectV2')],
  ['/project/p1/sites/new', 'New site', () => import('../components/create/v2/NewSiteV2')],
];

describe('v2 create form routes', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each(CASES)('%s: the page on the canvas', async (path, heading, load) => {
    await load();
    renderAt(path);
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeInTheDocument();
  });

  test.each([
    ['/project/p1/database/add', '/project/p1?add=database', 'Add a database'],
    ['/project/p1/containers/new', '/project/p1?add=app', 'New container'],
  ])('%s opens the Add service dialog', async (path, landing) => {
    renderAt(path);
    expect(await screen.findByTestId('landing')).toHaveTextContent(landing);
  });
});
