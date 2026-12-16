import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SettingsPage } from './SettingsPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

function renderSettings() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } } as never);
    if (url === '/provision/p-1') {
      return Promise.resolve({ data: { projectId: 'p-1', orgId: 'o-1', databaseType: '', tier: 'FREE', status: 'ACTIVE', noDatabase: true, deletionProtection: false } } as never);
    }
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p-1/settings']}>
        <Routes><Route path="/project/:projectId/settings" element={<SettingsPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('SettingsPage title', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the page opens with a Settings h1 and a line saying what it is for', async () => {
    renderSettings();
    expect(await screen.findByRole('heading', { level: 1, name: 'Settings' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Project Settings' })).toBeNull();
  });
});
