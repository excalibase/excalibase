import { describe, test, expect, beforeEach, vi } from 'vitest';
import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SetupPage } from './SetupPage';
import { VaultGuard } from '../components/auth/VaultGuard';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import { useHeldSecret } from '../stores/held-secret';
import { useUnsavedVaultKeys } from '../stores/unsaved-vault-keys';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

// The server's vault is open straight after its initialization.
function renderApp(entry = '/setup', unsealProvider = 'manual') {
  const vault = { initialized: false, sealed: true, unsealProvider };
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/vault/status') return Promise.resolve({ data: { ...vault } } as never);
    if (url === '/auth/setup-status') return Promise.resolve({ data: { hasAdmin: true } } as never);
    return Promise.resolve({ data: {} } as never);
  });
  vi.mocked(api.post).mockImplementation((url: string) => {
    if (url !== '/vault/init') return Promise.reject(new Error(`unexpected POST ${url}`));
    vault.initialized = true;
    vault.sealed = false;
    return Promise.resolve({ data: { shares: ['the-only-key'], threshold: 1 } } as never);
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[entry]}>
        <Routes>
          <Route element={<VaultGuard />}>
            <Route path="/setup" element={<SetupPage />} />
            <Route path="/" element={<div>home page</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { queryClient, view };
}

describe('SetupPage behind the vault guard', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useHeldSecret.setState({ holders: [] });
    useUnsavedVaultKeys.getState().confirm();
    localStorage.clear();
    sessionStorage.clear();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'founder', email: 'f@example.com', role: 'platform_admin' });
  });

  // The initialization leaves the vault open, and the guard took that as "set up": the shares,
  // shown once, were gone before anyone could read them.
  test('the shares stay on screen until the admin says they are saved', async () => {
    const user = userEvent.setup();
    renderApp();
    await user.click(await screen.findByTestId('vault-init-submit'));
    await screen.findByTestId('vault-setup-shares');
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([u]) => u === '/vault/status').length).toBeGreaterThan(1));
    await new Promise((r) => setTimeout(r, 50));

    expect(screen.getByText('the-only-key')).toBeInTheDocument();
    expect(screen.queryByText('home page')).not.toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toHaveLength(1);

    await user.click(screen.getByTestId('vault-shares-confirm'));
    await user.click(screen.getByTestId('vault-shares-continue'));
    expect(await screen.findByText('home page')).toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toHaveLength(0);
  });

  test('neither a sign-out, a cleared cache nor another route takes the keys away, and they are stored nowhere', async () => {
    const user = userEvent.setup();
    const { queryClient, view } = renderApp();
    await user.click(await screen.findByTestId('vault-init-submit'));
    await screen.findByTestId('vault-setup-shares');

    act(() => useAuthStore.getState().clearAuth());
    await act(() => queryClient.resetQueries());
    window.dispatchEvent(new Event('focus'));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.getByText('the-only-key')).toBeInTheDocument();
    expect(JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage })).not.toContain('the-only-key');

    view.unmount();
    renderApp('/');
    expect(await screen.findByText('the-only-key')).toBeInTheDocument();
  });

  test('closing or reloading the tab is warned about while the keys are unsaved', async () => {
    const user = userEvent.setup();
    renderApp();
    await user.click(await screen.findByTestId('vault-init-submit'));
    await screen.findByTestId('vault-setup-shares');

    const leaving = new Event('beforeunload', { cancelable: true });
    window.dispatchEvent(leaving);
    expect(leaving.defaultPrevented).toBe(true);
  });

  // With the key under KMS the server refuses a rekey (409): the screen must not offer one.
  test.each([['manual', true], ['awskms', false]])('the way out of a lost key is named only where it exists (%s)', async (provider, named) => {
    const user = userEvent.setup();
    renderApp('/setup', provider);
    await user.click(await screen.findByTestId('vault-init-submit'));
    const warning = await screen.findByTestId('vault-shares-warning');
    expect(warning.textContent?.includes('/api/vault/rekey')).toBe(named);
  });
});
