import { describe, expect, test, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { BackupsRoute, MetricsRoute, SchemaRoute, SqlEditorRoute, TablePermissionsRoute, TablesPanelRoute } from './V2PanelRoutes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('../components/schema/SchemaCanvas', () => ({ SchemaCanvas: () => <div /> }));

function Where() {
  const { pathname, search } = useLocation();
  return <p data-testid="where">{pathname}{search}</p>;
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
          <Route path="/project/:projectId" element={<Where />} />
          <Route path="/project/:projectId/database/tables" element={<TablesPanelRoute />} />
          <Route path="/project/:projectId/sql" element={<SqlEditorRoute />} />
          <Route path="/project/:projectId/schema" element={<SchemaRoute />} />
          <Route path="/project/:projectId/database/tables/:schema/:table/permissions" element={<TablePermissionsRoute />} />
          <Route path="/project/:projectId/operations/backups" element={<BackupsRoute />} />
          <Route path="/project/:projectId/monitoring/metrics" element={<MetricsRoute />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const CASES: [string, string][] = [
  ['/project/p1/database/tables', '/project/p1?service=database&tab=data'],
  ['/project/p1/sql', '/project/p1?service=database&tab=data&view=sql'],
  ['/project/p1/schema', '/project/p1?service=database&tab=data&view=schema'],
  ['/project/p1/database/tables/public/orders/permissions', '/project/p1?service=database&tab=data&view=api&table=orders'],
  ['/project/p1/operations/backups', '/project/p1?service=database&tab=backups'],
  ['/project/p1/monitoring/metrics', '/project/p1?service=database&tab=metrics'],
];

describe('the database page URLs', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each(CASES)('%s opens the panel with studio_v2 on', async (from, to) => {
    renderAt(from, true);
    expect(await screen.findByTestId('where')).toHaveTextContent(to);
  });

  test.each(CASES)('%s stays the v1 page with studio_v2 off', async (from) => {
    renderAt(from, false);
    // Wait for the config to load first: before it does, nothing redirects either.
    await vi.waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/config')).toBe(true));
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(screen.queryByTestId('where')).not.toBeInTheDocument();
  });
});
