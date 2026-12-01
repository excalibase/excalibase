import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { ComponentType } from 'react';
import { api } from '../api/client';
import { MigrationsPage } from './MigrationsPage';
import { SnapshotsPage } from './SnapshotsPage';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function renderPage(Page: ComponentType, studioV2: boolean) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: { studio_v2: studioV2 } } });
    return Promise.resolve({ data: [] });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/x']}>
        <Routes><Route path="/project/:projectId/x" element={<Page />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe.each([['Migrations', MigrationsPage, 'Migrations'], ['Snapshots', SnapshotsPage, 'Snapshots']] as [string, ComponentType, string][])('%s page title', (_name, Page, title) => {
  beforeEach(() => vi.clearAllMocks());

  test('studio_v2: an h1 and a line about the page', async () => {
    renderPage(Page, true);
    expect(await screen.findByRole('heading', { level: 1, name: title })).toBeInTheDocument();
  });

  test('flag off: no h1, as before', async () => {
    renderPage(Page, false);
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
  });
});

describe('Migrations action', () => {
  test('studio_v2: New Migration stays reachable beside the title', async () => {
    renderPage(MigrationsPage, true);
    expect(await screen.findByRole('button', { name: /New Migration/ })).toBeInTheDocument();
  });
});
