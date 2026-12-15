import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { TablesPage } from './TablesPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

function renderEmpty(studioV2: boolean, tables: unknown[] = []) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { studio_v2: studioV2 } } };
    if (url.endsWith('/tables')) return { data: tables };
    if (url.includes('/permissions')) return { data: { projectId: 'p1', version: 1, tables: [], functions: [], functionPermissions: [] } };
    if (url.includes('/sdk-keys')) return { data: { keys: [] } };
    if (url.includes('/cors')) return { data: { allowedOrigins: [], allowWildcard: false } };
    return { data: [] };
  }) as never);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/project/p1/database/tables']}>
        <Routes><Route path="/project/:projectId/database/tables" element={<TablesPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('empty tables state', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'dev', email: 'd@x.test', role: 'platform_admin' });
  });

  test('studio_v2 shows the first-API-call checklist when the project has no tables', async () => {
    renderEmpty(true);
    expect(await screen.findByTestId('first-api-call-guide')).toBeInTheDocument();
    expect(screen.getByText('No tables yet')).toBeInTheDocument();
  });

  test('studio_v2 with tables keeps the old prompt, not the checklist', async () => {
    renderEmpty(true, [{ name: 'orders', schema: 'public', type: 'BASE TABLE' }]);
    expect(await screen.findByText('Select a table from the sidebar')).toBeInTheDocument();
    expect(screen.queryByTestId('first-api-call-guide')).toBeNull();
  });

  test('flag off keeps the old empty state', async () => {
    renderEmpty(false);
    expect(await screen.findByText('Select a table from the sidebar')).toBeInTheDocument();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    expect(screen.queryByTestId('first-api-call-guide')).toBeNull();
  });
});
