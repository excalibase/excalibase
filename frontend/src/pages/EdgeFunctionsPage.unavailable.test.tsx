import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { EdgeFunctionsPage } from './EdgeFunctionsPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const BASE = '/projects/proj-1/functions';

function stubReads(config: Record<string, unknown>) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: config } as never);
    if (url === BASE) return Promise.resolve({ data: [] } as never);
    if (url === `${BASE}/runtime/status`) return Promise.resolve({ data: { status: 'healthy', healthy: true } } as never);
    if (url === `${BASE}/secrets`) return Promise.resolve({ data: [] } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/proj-1/functions']}>
        <Routes>
          <Route path="/project/:projectId/functions" element={<EdgeFunctionsPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// EXC-965: an install with no function runtime says so instead of offering a deploy that fails.
describe('EdgeFunctionsPage without a runtime', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
  });

  test('says functions are not available and offers no deploy', async () => {
    stubReads({ deploymentMode: 'selfhosted', singleHost: true, functions: false });
    renderPage();
    expect(await screen.findByTestId('functions-unavailable')).toHaveTextContent('functions are not available on this install');
    expect(screen.queryByTestId('create-fn-btn')).toBeNull();
  });

  test('offers the page when the install has a runtime', async () => {
    stubReads({ deploymentMode: 'selfhosted', singleHost: true, functions: true });
    renderPage();
    expect(await screen.findByTestId('create-fn-btn')).toBeInTheDocument();
    expect(screen.queryByTestId('functions-unavailable')).toBeNull();
  });

  test('asks nothing about functions until the install says what it offers', async () => {
    vi.mocked(api.get).mockImplementation((url: string) => (url === '/config' ? new Promise<never>(() => {}) : Promise.reject(new Error(`unexpected GET ${url}`))));
    renderPage();
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 30)); });
    expect(vi.mocked(api.get)).toHaveBeenCalledWith('/config');
    expect(vi.mocked(api.get).mock.calls.map(([url]) => url).filter((url) => url !== '/config')).toEqual([]);
  });
});
