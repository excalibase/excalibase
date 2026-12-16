import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { AddDatabaseRoute, NewContainerRoute, NewProjectRoute, NewSiteRoute } from './V2CreateRoutes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const Landing = () => <output data-testid="landing">{useLocation().pathname + useLocation().search}</output>;

function renderAt(path: string, flag: boolean) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', sites: true, appHosting: true, features: { studio_v2: flag } } };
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

// The v1 headings, or none for the project form which has no title of its own.
const CASES: [string, string, string | null][] = [
  ['/provision', 'New project', null],
  ['/project/p1/sites/new', 'New site', 'New site'],
];

describe('v2 create form routes', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each(CASES)('%s: the v2 page with the flag on', async (path, heading) => {
    renderAt(path, true);
    expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeInTheDocument();
  });

  test.each(CASES)('%s: the v1 page with the flag off', async (path, _h, v1) => {
    renderAt(path, false);
    if (v1) {
      expect(await screen.findByRole('heading', { name: v1 })).toBeInTheDocument();
      expect(screen.getByTestId('site-form-page')).toBeInTheDocument();
    } else {
      expect(await screen.findByTestId('provision-page')).toBeInTheDocument();
      expect(screen.queryByRole('heading', { level: 1 })).not.toBeInTheDocument();
    }
  });

  test.each([
    ['/project/p1/database/add', '/project/p1?add=database', 'Add a database'],
    ['/project/p1/containers/new', '/project/p1?add=app', 'New container'],
  ])('%s opens the Add service dialog with the flag on', async (path, landing) => {
    renderAt(path, true);
    expect(await screen.findByTestId('landing')).toHaveTextContent(landing);
  });

  test.each([
    ['/project/p1/database/add', 'Add a database'],
    ['/project/p1/containers/new', 'New container'],
  ])('%s keeps the v1 page with the flag off', async (path, heading) => {
    renderAt(path, false);
    expect(await screen.findByRole('heading', { name: heading })).toBeInTheDocument();
    expect(screen.queryByTestId('landing')).not.toBeInTheDocument();
  });
});
