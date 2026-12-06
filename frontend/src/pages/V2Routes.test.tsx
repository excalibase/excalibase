import { describe, test, expect, beforeAll, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SchemaRoute, SqlEditorRoute } from './V2Routes';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('../components/schema/SchemaCanvas', () => ({ SchemaCanvas: () => <div /> }));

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
          <Route path="/project/:projectId/sql" element={<SqlEditorRoute />} />
          <Route path="/project/:projectId/schema" element={<SchemaRoute />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('v2 page routes', () => {
  // The route loads the editor with React.lazy; a cold import in a busy full run outlasts findBy's 1000 ms.
  beforeAll(async () => {
    await import('../components/sql/v2/SqlEditorV2');
  });

  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
  });

  test('flag on: the SQL editor is the v2 page', async () => {
    renderAt('/project/p1/sql', true);
    expect(await screen.findByRole('heading', { name: 'SQL editor' })).toBeInTheDocument();
  });

  test('flag off: the SQL editor is the v1 page', async () => {
    renderAt('/project/p1/sql', false);
    expect(await screen.findByTestId('sql-editor-page')).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'SQL editor' })).not.toBeInTheDocument();
  });

  test('flag on: the schema is the v2 page', async () => {
    renderAt('/project/p1/schema', true);
    expect(await screen.findByRole('heading', { name: 'Schema' })).toBeInTheDocument();
  });

  test('flag off: the schema is the v1 page', async () => {
    renderAt('/project/p1/schema', false);
    expect(await screen.findByText('No tables found')).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Schema' })).not.toBeInTheDocument();
  });
});
