import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import App from './App';
import { api } from './api/client';
import { useAuthStore } from './stores/auth-store';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

// A page's code is loaded on its first visit, which a busy machine may not do within the default second.
const FIRST_LOAD = { timeout: 15_000 };

function serve(features: object) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    const bodies: Record<string, unknown> = {
      '/config': { deploymentMode: 'cloud', features },
      '/vault/status': { initialized: true, sealed: false },
      '/auth/setup-status': { hasAdmin: true },
      '/auth/account/deletion-preview': { soloOrgs: [], sharedOrgs: [], projects: [], protectedProjects: [], unscheduledProjects: [], teamKeys: [], keys: [], suspended: false, lastAdmin: false, canDelete: true, graceDays: 7 },
    };
    return Promise.resolve({ data: bodies[url] ?? [] }) as never;
  });
}

function renderAt(path: string) {
  useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'dev@example.test', role: 'user' }, isAuthenticated: true });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}><App /></MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('/usage is served', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the page is served', { timeout: 20_000 }, async () => {
    serve({});
    renderAt('/usage');
    expect(await screen.findByTestId('usage-page', {}, FIRST_LOAD)).toBeInTheDocument();
  });
});

describe.each([
  ['/account', 'account-page'],
  ['/project/p1/variables', 'project-variables'],
])('%s is served', (path, testId) => {
  beforeEach(() => vi.clearAllMocks());

  test('the page is served', { timeout: 20_000 }, async () => {
    serve({});
    renderAt(path);
    expect(await screen.findByTestId(testId, {}, FIRST_LOAD)).toBeInTheDocument();
  });
});
