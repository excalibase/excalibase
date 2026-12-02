import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { ComponentType } from 'react';
import { api } from '../api/client';
import { RolesPage } from './RolesPage';
import { ExtensionsPage } from './ExtensionsPage';
import { TypesPage } from './TypesPage';
import { TriggersPage } from './TriggersPage';
import { IndexesPage } from './IndexesPage';
import { FunctionsPage } from './FunctionsPage';
import { RlsPage } from './RlsPage';
import { RealtimePage } from './RealtimePage';
import { ApiInfoPage } from './ApiInfoPage';
import { EdgeFunctionsPage } from './EdgeFunctionsPage';
import { ConnectAiToolPage } from './ConnectAiToolPage';
import { VaultPage } from './VaultPage';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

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

const PAGES: [string, ComponentType, string, string][] = [
  ['Roles', RolesPage, 'Roles', 'Database Roles'],
  ['Extensions', ExtensionsPage, 'Extensions', 'Extensions'],
  ['Types', TypesPage, 'Types', 'User-Defined Types'],
  ['Triggers', TriggersPage, 'Triggers', 'Triggers'],
  ['Indexes', IndexesPage, 'Indexes', 'Indexes'],
  ['Functions', FunctionsPage, 'Functions', 'Database Functions'],
  ['RLS', RlsPage, 'Row-Level Security', 'Row-Level Security'],
  ['Realtime', RealtimePage, 'Realtime', 'Realtime'],
  ['API', ApiInfoPage, 'API', 'API'],
  ['Edge functions', EdgeFunctionsPage, 'Edge Functions', 'Edge Functions'],
  ['AI tool', ConnectAiToolPage, 'Connect your AI tool', 'Connect your AI tool'],
  ['Vault', VaultPage, 'Vault Secrets', 'Vault Secrets'],
];

describe.each(PAGES)('%s page title', (_name, Page, title, oldTitle) => {
  beforeEach(() => vi.clearAllMocks());

  test('studio_v2: an h1 and a line about the page', async () => {
    renderPage(Page, true);
    expect(await screen.findByRole('heading', { level: 1, name: title })).toBeInTheDocument();
  });

  test('flag off: the old h3 and no h1', async () => {
    renderPage(Page, false);
    expect(await screen.findByRole('heading', { level: 3, name: oldTitle })).toBeInTheDocument();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
  });
});
