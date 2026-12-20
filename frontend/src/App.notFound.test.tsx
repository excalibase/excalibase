import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import App from './App';
import { api } from './api/client';
import { useAuthStore } from './stores/auth-store';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

// Cold module loads can be slow on a busy machine; every wait below is for a state, never for a time.
const SLOW = { timeout: 15_000 };

function serve() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    const bodies: Record<string, unknown> = {
      '/config': { deploymentMode: 'selfhosted', features: { studio_v2: true } },
      '/vault/status': { initialized: true, sealed: false },
      '/auth/setup-status': { hasAdmin: true },
      '/projects/p1': { projectId: 'p1', name: 'shop', noDatabase: false, status: 'ACTIVE' },
    };
    return Promise.resolve({ data: bodies[url] ?? [] }) as never;
  });
}

function renderAt(path: string) {
  useAuthStore.setState({ user: { id: '1', username: 'dev', email: 'd@e.test', role: 'user' }, isAuthenticated: true });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[path]}><App /></MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('an unknown project page', () => {
  beforeEach(() => vi.clearAllMocks());

  test('says the page is not found inside the normal layout, with a link back to the project', async () => {
    serve();
    renderAt('/project/p1/no-such-page');
    expect(await screen.findByRole('heading', { name: 'Page not found' }, SLOW)).toBeInTheDocument();
    expect(screen.getByRole('navigation', { name: 'Project' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Back to the project' })).toHaveAttribute('href', '/project/p1');
  }, 30_000);
});

describe('the projects list typed by hand', () => {
  beforeEach(() => vi.clearAllMocks());

  test('/projects opens the projects list, not "Page not found"', async () => {
    serve();
    const base = vi.mocked(api.get).getMockImplementation();
    vi.mocked(api.get).mockImplementation(((url: string) => url === '/orgs'
      ? Promise.resolve({ data: [{ id: 'o1', name: 'Acme', slug: 'a', tier: 'FREE', role: 'owner' }] })
      : base?.(url)) as never);
    renderAt('/projects');
    expect(await screen.findByRole('heading', { name: 'Projects' }, SLOW)).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Page not found' })).not.toBeInTheDocument();
  }, 30_000);
});

describe('an unknown top-level URL', () => {
  beforeEach(() => vi.clearAllMocks());

  test('signed in: says the page is not found, with a link home', async () => {
    serve();
    renderAt('/does-not-exist');
    expect(await screen.findByRole('heading', { name: 'Page not found' }, SLOW)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Back to home' })).toHaveAttribute('href', '/');
  }, 30_000);

  test('signed out: the same page, not a blank one or a sign-in redirect', async () => {
    serve();
    useAuthStore.setState({ user: null, isAuthenticated: false });
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/does-not-exist']}><App /></MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByRole('heading', { name: 'Page not found' }, SLOW)).toBeInTheDocument();
  }, 30_000);

  // Control: a known page is still served, so the catch-all does not shadow real routes.
  test('a known page is not swallowed by the catch-all', async () => {
    serve();
    renderAt('/usage');
    expect(await screen.findByTestId('usage-page', {}, SLOW)).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Page not found' })).not.toBeInTheDocument();
  }, 30_000);
});
