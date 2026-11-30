import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SchemaDesignerPage } from './SchemaDesignerPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));
vi.mock('../components/schema/SchemaCanvas', () => ({ SchemaCanvas: () => <div /> }));

const NAME = 'a/../b?x#y';

describe('SchemaDesignerPage', () => {
  beforeEach(() => vi.clearAllMocks());

  test('a table name is encoded in the columns path so it cannot redirect the request', async () => {
    vi.mocked(api.get).mockImplementation(((url: string) => {
      if (url === '/schema/p1/tables') return Promise.resolve({ data: [{ name: NAME, schema: 'public', type: 'table', comment: null }] });
      return Promise.resolve({ data: [] });
    }) as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/project/p1/schema']}>
          <Routes><Route path="/project/:projectId/schema" element={<SchemaDesignerPage />} /></Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(api.get).toHaveBeenCalledWith(`/schema/p1/tables/${encodeURIComponent(NAME)}/columns`));
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('../'))).toBe(false);
  });
});
