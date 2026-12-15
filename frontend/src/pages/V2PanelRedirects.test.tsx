import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { DatabaseTabRoute } from './V2PanelRedirects';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));

function Where() {
  const { pathname, search } = useLocation();
  return <p data-testid="where">{pathname + search}</p>;
}
const V1 = () => <p>v1 page</p>;

function renderAt(path: string, flag: boolean) {
  vi.mocked(api.get).mockImplementation(((url: string) =>
    Promise.resolve({ data: url === '/config' ? { deploymentMode: 'cloud', features: { studio_v2: flag } } : [] })) as never);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/project/:projectId/database/tables" element={<DatabaseTabRoute tab="data" V1={V1} />} />
          <Route path="/project/:projectId/database/overview" element={<DatabaseTabRoute tab="overview" V1={V1} />} />
          <Route path="/project/:projectId/operations/backups" element={<DatabaseTabRoute tab="backups" V1={V1} />} />
          <Route path="/project/:projectId/monitoring/metrics" element={<DatabaseTabRoute tab="metrics" V1={V1} />} />
          <Route path="/project/:projectId/monitoring/logs" element={<DatabaseTabRoute tab="logs" V1={V1} />} />
          <Route path="/project/:projectId" element={<Where />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('old project URLs open the new shell', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each([
    ['/project/p1/database/tables', 'data'],
    ['/project/p1/database/overview', 'overview'],
    ['/project/p1/operations/backups', 'backups'],
    ['/project/p1/monitoring/metrics', 'metrics'],
    ['/project/p1/monitoring/logs', 'logs'],
  ])('%s opens the database panel on %s', async (path, tab) => {
    renderAt(path, true);
    expect(await screen.findByTestId('where')).toHaveTextContent(`/project/p1?service=database&tab=${tab}`);
    expect(screen.queryByText('v1 page')).toBeNull();
  });

  test('other query parameters go along', async () => {
    renderAt('/project/p1/database/tables?x=1', true);
    expect(await screen.findByTestId('where')).toHaveTextContent('/project/p1?x=1&service=database&tab=data');
  });

  test('flag off: the v1 page stays (control: same URL, only the flag differs)', async () => {
    renderAt('/project/p1/database/tables', false);
    expect(await screen.findByText('v1 page')).toBeInTheDocument();
  });
});
