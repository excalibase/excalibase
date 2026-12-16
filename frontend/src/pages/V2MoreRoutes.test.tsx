import { describe, expect, test, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { DocumentsRoute, ExtensionsRoute, FunctionsRoute, IndexesRoute, MigrationsRoute, MongoUsersRoute, RolesRoute, RlsRoute, SnapshotsRoute, TriggersRoute, TypesRoute } from './V2MoreRoutes';
import { AdvisorsRoute } from './V2MonitoringRoutes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function Where() {
  const { pathname, search } = useLocation();
  return <p data-testid="where">{pathname}{search}</p>;
}

const ROUTES: [string, React.ComponentType][] = [
  ['database/extensions', ExtensionsRoute], ['database/roles', RolesRoute], ['database/rls', RlsRoute], ['database/triggers', TriggersRoute],
  ['database/types', TypesRoute], ['database/documents', DocumentsRoute], ['database/mongo-users', MongoUsersRoute], ['database/indexes', IndexesRoute],
  ['database/functions', FunctionsRoute], ['database/advisors', AdvisorsRoute], ['operations/migrations', MigrationsRoute], ['operations/snapshots', SnapshotsRoute],
];

function renderAt(path: string, flag: boolean) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: { studio_v2: flag } } });
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o', name: 'o', role: 'owner' }] });
    return Promise.resolve({ data: [] });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/project/:projectId" element={<Where />} />
          {ROUTES.map(([where, Element]) => <Route key={where} path={`/project/:projectId/${where}`} element={<Element />} />)}
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const CASES = ROUTES.map(([path]) => [`/project/p1/${path}`, `/project/p1?service=database&tab=more&view=${path.split('/')[1]}`] as [string, string]);

describe('the old database page URLs', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each(CASES)('%s opens the More tab with studio_v2 on', async (from, to) => {
    renderAt(from, true);
    expect(await screen.findByTestId('where')).toHaveTextContent(to);
  });

  test('a query string and hash survive the redirect', async () => {
    renderAt('/project/p1/database/roles?x=1', true);
    expect(await screen.findByTestId('where')).toHaveTextContent('x=1');
  });

  test.each(CASES)('%s does not redirect with studio_v2 off', async (from) => {
    renderAt(from, false);
    await vi.waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/config')).toBe(true));
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(screen.queryByTestId('where')).not.toBeInTheDocument();
  });
});
