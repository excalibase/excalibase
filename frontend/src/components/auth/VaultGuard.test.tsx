import { describe, test, expect, beforeEach, vi } from 'vitest';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { VaultGuard } from './VaultGuard';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';

vi.mock('../../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn() },
}));

function renderWithRoutes(initialEntries: string[]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={initialEntries}>
        <Routes>
          <Route element={<VaultGuard />}>
            <Route path="/setup" element={<div data-testid="setup-page">SETUP</div>} />
            <Route path="/" element={<div data-testid="home">HOME</div>} />
            <Route path="/login" element={<div data-testid="login">LOGIN</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function mockGuardState(opts: { initialized?: boolean; sealed?: boolean; hasAdmin?: boolean } = {}) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/vault/status') {
      return Promise.resolve({
        data: {
          initialized: opts.initialized ?? true,
          sealed: opts.sealed ?? false,
          threshold: 1,
          shares: 1,
          progress: 0,
          type: 'shamir',
        },
      } as never);
    }
    if (url === '/auth/setup-status') {
      return Promise.resolve({ data: { hasAdmin: opts.hasAdmin ?? true } } as never);
    }
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

describe('VaultGuard', () => {
  beforeEach(() => vi.clearAllMocks());

  test('redirects to /setup when vault is uninitialized', async () => {
    mockGuardState({ initialized: false, sealed: true, hasAdmin: false });
    renderWithRoutes(['/']);
    expect(await screen.findByTestId('setup-page')).toBeInTheDocument();
    expect(screen.queryByTestId('home')).not.toBeInTheDocument();
  });

  test('redirects to /setup when vault is initialized but sealed', async () => {
    mockGuardState({ initialized: true, sealed: true, hasAdmin: true });
    renderWithRoutes(['/']);
    expect(await screen.findByTestId('setup-page')).toBeInTheDocument();
  });

  test('redirects to /setup when no admin user exists', async () => {
    mockGuardState({ initialized: true, sealed: false, hasAdmin: false });
    renderWithRoutes(['/']);
    expect(await screen.findByTestId('setup-page')).toBeInTheDocument();
  });

  test('lets app render when initialized + unsealed + admin exists', async () => {
    mockGuardState({ initialized: true, sealed: false, hasAdmin: true });
    renderWithRoutes(['/']);
    expect(await screen.findByTestId('home')).toBeInTheDocument();
  });

  test('redirects /setup back to / when setup is complete', async () => {
    mockGuardState({ initialized: true, sealed: false, hasAdmin: true });
    renderWithRoutes(['/setup']);
    expect(await screen.findByTestId('home')).toBeInTheDocument();
    expect(screen.queryByTestId('setup-page')).not.toBeInTheDocument();
  });

  test('keeps user on /setup while wizard is incomplete', async () => {
    mockGuardState({ initialized: false, sealed: true, hasAdmin: false });
    renderWithRoutes(['/setup']);
    expect(await screen.findByTestId('setup-page')).toBeInTheDocument();
  });

  test('shows an error with a way to try again when a status read keeps failing, never a spinner for good', async () => {
    const limited = { response: { status: 429, headers: { 'retry-after': '0' } } };
    vi.mocked(api.get).mockImplementation((url: string) =>
      url === '/vault/status'
        ? (Promise.resolve({ data: { initialized: true, sealed: false, threshold: 1, shares: 1, progress: 0, type: 'shamir' } }) as never)
        : (Promise.reject(limited) as never),
    );
    renderWithRoutes(['/']);
    expect(await screen.findByText(/could not reach the platform/i, {}, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.queryByTestId('home')).not.toBeInTheDocument();

    mockGuardState({ initialized: true, sealed: false, hasAdmin: true });
    fireEvent.click(screen.getByRole('button', { name: /try again/i }));
    expect(await screen.findByTestId('home')).toBeInTheDocument();
  });

  test('rides out a rate limit: the page opens once the server lets the read through', async () => {
    const limited = { response: { status: 429, headers: { 'retry-after': '0' } } };
    let setupReads = 0;
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/vault/status') {
        return Promise.resolve({ data: { initialized: true, sealed: false, threshold: 1, shares: 1, progress: 0, type: 'shamir' } }) as never;
      }
      setupReads += 1;
      return (setupReads <= 2 ? Promise.reject(limited) : Promise.resolve({ data: { hasAdmin: true } })) as never;
    });
    renderWithRoutes(['/']);
    expect(await screen.findByTestId('home', {}, { timeout: 5000 })).toBeInTheDocument();
    expect(setupReads).toBe(3);
  });

  test('asks for the config and the vault status again once someone signs in', async () => {
    mockGuardState({ initialized: true, sealed: false, hasAdmin: true });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const invalidate = vi.spyOn(client, 'invalidateQueries');
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/']}>
          <Routes>
            <Route element={<VaultGuard />}>
              <Route path="/" element={<div data-testid="home">HOME</div>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await screen.findByTestId('home');
    expect(invalidate).not.toHaveBeenCalled();
    act(() => useAuthStore.getState().setAuth({ id: 'u1', email: 'a@b.test' } as never));
    const keys = invalidate.mock.calls.map((c) => JSON.stringify(c[0]?.queryKey));
    expect(keys).toContain('["config"]');
    expect(keys).toContain('["vault","status"]');
    act(() => useAuthStore.setState({ user: null, isAuthenticated: false }));
  });
});
