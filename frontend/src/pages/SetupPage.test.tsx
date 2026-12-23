import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SetupPage } from './SetupPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import { useUnsavedVaultKeys } from '../stores/unsaved-vault-keys';

// Non-secret placeholder password typed into the form / asserted in tests.
const TEST_PASSWORD_PLACEHOLDER = ['Founder', '1', '!'].join('');

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn() },
}));

interface State {
  initialized: boolean;
  sealed: boolean;
  threshold: number;
  shares: number;
  progress: number;
  hasAdmin: boolean;
  unsealProvider?: string;
  unsealStatus?: number;
  // What the server tells a caller who is not signed in: the seal state and the unseal kind, nothing else.
  anonymous?: boolean;
}

function renderPage(initial: State) {
  const state = { ...initial };

  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/vault/status' && state.anonymous) {
      return Promise.resolve({
        data: {
          initialized: state.initialized,
          sealed: state.sealed,
          unsealProvider: state.unsealProvider ?? 'plaintext',
        },
      } as never);
    }
    if (url === '/vault/status') {
      return Promise.resolve({
        data: {
          initialized: state.initialized,
          sealed: state.sealed,
          threshold: state.threshold,
          shares: state.shares,
          progress: state.progress,
          type: 'shamir',
          unsealProvider: state.unsealProvider ?? 'plaintext',
        },
      } as never);
    }
    if (url === '/auth/setup-status') {
      return Promise.resolve({ data: { hasAdmin: state.hasAdmin } } as never);
    }
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });

  vi.mocked(api.post).mockImplementation((url: string, body: unknown) => {
    if (url === '/vault/init') {
      const b = body as { shares: number; threshold: number };
      state.initialized = true;
      state.sealed = true;
      state.threshold = b.threshold;
      state.shares = b.shares;
      const shares = Array.from({ length: b.shares }, (_, i) => `share-${i}`);
      return Promise.resolve({ data: { shares, threshold: b.threshold } } as never);
    }
    if (url === '/auth/login') {
      return Promise.resolve({
        data: {
          user: { id: 'u1', username: 'founder', email: 'f@example.com', role: 'platform_admin' },
        },
      } as never);
    }
    if (url === '/vault/unseal' && state.unsealStatus) {
      return Promise.reject({
        response: { status: state.unsealStatus, data: { error: 'auth required' } },
      });
    }
    if (url === '/vault/unseal') {
      state.progress += 1;
      if (state.progress >= state.threshold) {
        state.sealed = false;
        state.progress = 0;
      }
      return Promise.resolve({
        data: { sealed: state.sealed, progress: state.progress, threshold: state.threshold },
      } as never);
    }
    if (url === '/auth/register') {
      state.hasAdmin = true;
      return Promise.resolve({
        data: {
          token: 'pat-bootstrap',
          user: {
            id: 'u1',
            username: (body as { username: string }).username,
            email: (body as { email: string }).email,
            role: 'platform_admin',
          },
        },
      } as never);
    }
    return Promise.reject(new Error(`unexpected POST ${url}`));
  });

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const utils = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/setup']}>
        <Routes>
          <Route path="/setup" element={<SetupPage />} />
          <Route path="/" element={<div data-testid="dashboard">DASHBOARD</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...utils, state };
}

beforeEach(() => useUnsavedVaultKeys.getState().confirm());

const signInAsAdmin = () => useAuthStore
  .getState()
  .setAuth({ id: 'u1', username: 'founder', email: 'f@example.com', role: 'platform_admin' });

describe('SetupPage in the sign-in card', () => {
  beforeEach(() => { vi.clearAllMocks(); useAuthStore.getState().clearAuth(); });

  test('the step title is the page\'s one h1, and the submit is the primary button', async () => {
    renderPage({ initialized: false, sealed: true, threshold: 1, shares: 1, progress: 0, hasAdmin: false });
    const heading = await screen.findByRole('heading', { level: 1 });
    expect(heading).toBeInTheDocument();
    expect(screen.queryAllByRole('heading', { level: 2 })).toHaveLength(0);
    expect(document.querySelector('button.pri')).not.toBeNull();
  });
});

describe('SetupPage', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().clearAuth();
    useUnsavedVaultKeys.getState().confirm();
  });

  test('renders admin step first on a virgin setup (SEC-C1: admin before vault)', async () => {
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: false,
    });
    expect(await screen.findByTestId('vault-setup-admin')).toBeInTheDocument();
  });

  // EXC-451: the first admin now needs a one-time setup token — printed to
  // the server log at startup — so the wizard must ask for it and explain
  // where to find it.
  test('admin step shows the setup token field with log hint', async () => {
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: false,
    });
    await screen.findByTestId('vault-setup-admin');
    expect(screen.getByTestId('admin-setup-token')).toBeInTheDocument();
    expect(screen.getByText('printed in the server log on first start')).toBeInTheDocument();
  });

  test('admin step shows example username and email', async () => {
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: false,
    });
    await screen.findByTestId('vault-setup-admin');
    expect(screen.getByTestId('admin-username')).toHaveAttribute('placeholder', 'admin');
    expect(screen.getByTestId('admin-email')).toHaveAttribute('placeholder', 'you@company.com');
  });

  // EXC-1218: a single host registers its admin before anyone opens Studio, so the first visitor is signed
  // out, and the vault init needs an admin session.
  test('the init step asks a signed-out admin to sign in first', async () => {
    const user = userEvent.setup();
    renderPage({ initialized: false, sealed: true, threshold: 0, shares: 0, progress: 0, hasAdmin: true });

    await screen.findByTestId('vault-setup-init');
    expect(screen.queryByTestId('vault-init-submit')).not.toBeInTheDocument();
    expect(screen.getByText(/to initialize the vault/i)).toBeInTheDocument();
    await user.type(screen.getByTestId('vault-unseal-signin-username'), 'founder');
    await user.type(screen.getByTestId('vault-unseal-signin-password'), TEST_PASSWORD_PLACEHOLDER);
    await user.click(screen.getByRole('button', { name: /sign in/i }));

    expect(await screen.findByTestId('vault-init-submit')).toBeInTheDocument();
  });

  test('an init refused for an ended session asks for the sign-in again', async () => {
    const user = userEvent.setup();
    signInAsAdmin();
    renderPage({ initialized: false, sealed: true, threshold: 0, shares: 0, progress: 0, hasAdmin: true });
    await screen.findByTestId('vault-setup-init');
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 401, data: { error: 'unauthorized' } } });
    await user.click(screen.getByTestId('vault-init-submit'));

    expect(await screen.findByTestId('vault-unseal-signin')).toBeInTheDocument();
  });

  test('renders init step once the admin exists', async () => {
    signInAsAdmin();
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
    });
    expect(await screen.findByTestId('vault-setup-init')).toBeInTheDocument();
    expect(screen.getByTestId('vault-init-shares')).toHaveValue('5');
    expect(screen.getByTestId('vault-init-threshold')).toHaveValue('3');
  });

  test('rejects non-numeric shares input via inline error', async () => {
    const user = userEvent.setup();
    signInAsAdmin();
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
    });

    await screen.findByTestId('vault-setup-init');
    const sharesInput = screen.getByTestId('vault-init-shares');
    await user.clear(sharesInput);
    await user.type(sharesInput, '0');
    // Trigger validation by tabbing
    await user.tab();

    await waitFor(() => {
      expect(screen.getByTestId('vault-init-shares-error')).toBeInTheDocument();
    });
  });

  test('init flow advances to shares-display when backend returns shares', async () => {
    const user = userEvent.setup();
    signInAsAdmin();
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
    });

    await screen.findByTestId('vault-setup-init');
    await user.click(screen.getByTestId('vault-init-submit'));

    expect(await screen.findByTestId('vault-setup-shares')).toBeInTheDocument();
    // 5 shares rendered as copy buttons
    for (let i = 0; i < 5; i++) {
      expect(screen.getByTestId(`vault-share-copy-${i}`)).toBeInTheDocument();
    }
  });

  test('Continue button stays disabled until user confirms saving shares', async () => {
    const user = userEvent.setup();
    signInAsAdmin();
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
    });

    await screen.findByTestId('vault-setup-init');
    await user.click(screen.getByTestId('vault-init-submit'));

    const continueBtn = await screen.findByTestId('vault-shares-continue');
    expect(continueBtn).toBeDisabled();

    await user.click(screen.getByTestId('vault-shares-confirm'));
    expect(continueBtn).toBeEnabled();
  });

  test('renders unseal step when vault is initialized but sealed', async () => {
    renderPage({
      initialized: true,
      sealed: true,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: true,
    });
    expect(await screen.findByTestId('vault-setup-unseal')).toBeInTheDocument();
  });

  // EXC-579: after a restart the vault is sealed and the admin may be signed
  // out; the unseal call needs an admin session, so sign-in comes first.
  test('a sealed vault asks a signed-out admin to sign in before the key', async () => {
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: true,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: true,
    });

    expect(await screen.findByTestId('vault-unseal-signin')).toBeInTheDocument();
    expect(screen.queryByTestId('vault-unseal-input')).not.toBeInTheDocument();

    await user.type(screen.getByTestId('vault-unseal-signin-username'), 'founder');
    await user.type(screen.getByTestId('vault-unseal-signin-password'), TEST_PASSWORD_PLACEHOLDER);
    await user.click(screen.getByTestId('vault-unseal-signin-submit'));

    expect(await screen.findByTestId('vault-unseal-input')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/login', {
      username: 'founder',
      password: TEST_PASSWORD_PLACEHOLDER,
    });
  });

  test('manual unseal explains the vault is sealed after every restart', async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u1', username: 'founder', email: 'f@example.com', role: 'platform_admin' });
    renderPage({
      initialized: true,
      sealed: true,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: true,
      unsealProvider: 'manual',
    });
    expect(await screen.findByTestId('vault-unseal-manual-note')).toHaveTextContent(
      /every restart/i,
    );
  });

  // Sealed, nobody can sign in, so the signed-out status is all Studio has: it must name the manual unseal.
  test('a signed-out sealed manual vault shows the manual note beside the sign-in', async () => {
    renderPage({
      initialized: true,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
      unsealProvider: 'manual',
      anonymous: true,
    });
    expect(await screen.findByTestId('vault-unseal-signin')).toBeInTheDocument();
    expect(screen.getByTestId('vault-unseal-manual-note')).toHaveTextContent(/every restart/i);
  });

  test('a signed-out sealed vault that is not manual shows no manual note', async () => {
    renderPage({
      initialized: true,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
      unsealProvider: 'awskms',
      anonymous: true,
    });
    expect(await screen.findByTestId('vault-unseal-signin')).toBeInTheDocument();
    expect(screen.queryByTestId('vault-unseal-manual-note')).not.toBeInTheDocument();
  });

  test('an expired session on unseal returns to sign-in', async () => {
    const user = userEvent.setup();
    useAuthStore
      .getState()
      .setAuth({ id: 'u1', username: 'founder', email: 'f@example.com', role: 'platform_admin' });
    renderPage({
      initialized: true,
      sealed: true,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: true,
      unsealStatus: 401,
    });

    await user.type(await screen.findByTestId('vault-unseal-input'), 'the-key');
    await user.click(screen.getByTestId('vault-unseal-submit'));

    expect(await screen.findByTestId('vault-unseal-signin')).toBeInTheDocument();
  });

  test('admin step renders when vault unsealed but no admin yet', async () => {
    renderPage({
      initialized: true,
      sealed: false,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: false,
    });
    expect(await screen.findByTestId('vault-setup-admin')).toBeInTheDocument();
  });

  test('admin form signs the admin in and redirects to /', async () => {
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: false,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: false,
    });

    await screen.findByTestId('vault-setup-admin');
    await user.type(screen.getByTestId('admin-username'), 'founder');
    await user.type(screen.getByTestId('admin-email'), 'founder@example.com');
    await user.type(screen.getByTestId('admin-password'), TEST_PASSWORD_PLACEHOLDER);
    await user.type(screen.getByTestId('admin-password-confirm'), TEST_PASSWORD_PLACEHOLDER);
    await user.type(screen.getByTestId('admin-setup-token'), ' the-one-time-token  ');

    const submit = screen.getByTestId('admin-submit');
    await waitFor(() => expect(submit).toBeEnabled());
    await user.click(submit);

    await waitFor(() => {
      expect(api.post).toHaveBeenCalledWith('/auth/register', {
        username: 'founder',
        email: 'founder@example.com',
        password: TEST_PASSWORD_PLACEHOLDER,
        setupToken: 'the-one-time-token',
      });
    });
    await waitFor(() => {
      // The session lives only in the server's httpOnly cookie; nothing a
      // script can read holds it.
      expect(useAuthStore.getState().isAuthenticated).toBe(true);
      expect(useAuthStore.getState().user?.role).toBe('platform_admin');
      expect(localStorage.getItem('auth_token')).toBeNull();
      expect(JSON.stringify(localStorage)).not.toContain('pat-bootstrap');
    });
    expect(await screen.findByTestId('dashboard')).toBeInTheDocument();
  });

  test("a refused admin registration shows the server's reason", async () => {
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: false,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: false,
    });
    await screen.findByTestId('vault-setup-admin');
    vi.mocked(api.post).mockRejectedValueOnce({
      message: 'Request failed with status code 403',
      response: { status: 403, data: { error: 'invalid setup token' } },
    });
    await user.type(screen.getByTestId('admin-username'), 'founder');
    await user.type(screen.getByTestId('admin-email'), 'founder@example.com');
    await user.type(screen.getByTestId('admin-password'), TEST_PASSWORD_PLACEHOLDER);
    await user.type(screen.getByTestId('admin-password-confirm'), TEST_PASSWORD_PLACEHOLDER);
    await user.type(screen.getByTestId('admin-setup-token'), 'wrong');
    await user.click(screen.getByTestId('admin-submit'));
    expect(await screen.findByText('invalid setup token')).toBeInTheDocument();
    expect(screen.queryByText(/status code/)).not.toBeInTheDocument();
  });

  test('admin form stays disabled while the confirmation differs', async () => {
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: false,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: false,
    });

    await screen.findByTestId('vault-setup-admin');
    await user.type(screen.getByTestId('admin-username'), 'founder');
    await user.type(screen.getByTestId('admin-email'), 'founder@example.com');
    await user.type(screen.getByTestId('admin-password'), TEST_PASSWORD_PLACEHOLDER);
    await user.type(screen.getByTestId('admin-password-confirm'), `${TEST_PASSWORD_PLACEHOLDER}x`);
    await user.type(screen.getByTestId('admin-setup-token'), ' the-one-time-token  ');

    expect(screen.getByText("Passwords don't match")).toBeInTheDocument();
    expect(screen.getByTestId('admin-submit')).toBeDisabled();
  });

  test('admin form starts disabled before any password is chosen', async () => {
    renderPage({
      initialized: true,
      sealed: false,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: false,
    });
    await screen.findByTestId('vault-setup-admin');
    expect(screen.getByTestId('admin-submit')).toBeDisabled();
  });

  test('admin form rejects too-short username via inline error', async () => {
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: false,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: false,
    });

    await screen.findByTestId('vault-setup-admin');
    await user.type(screen.getByTestId('admin-username'), 'ab');
    await user.tab();

    await waitFor(() => {
      expect(screen.getByTestId('admin-username-error')).toBeInTheDocument();
    });
  });

  test('admin form holds the first username to the sign-up rule', async () => {
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: false,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: false,
    });

    await screen.findByTestId('vault-setup-admin');
    await user.type(screen.getByTestId('admin-username'), 'the-admin');
    await user.tab();

    expect(await screen.findByTestId('admin-username-error')).toHaveTextContent(
      'Use 3–32 letters, numbers or underscores',
    );
  });

  test('shares step copy-to-clipboard hits the clipboard API', async () => {
    const user = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      writable: true,
      configurable: true,
    });

    signInAsAdmin();
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
    });
    await screen.findByTestId('vault-setup-init');
    await user.click(screen.getByTestId('vault-init-submit'));
    await screen.findByTestId('vault-setup-shares');

    await user.click(screen.getByTestId('vault-share-copy-0'));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('share-0'));
  });

  test('shares step continue button advances to unseal once confirmed', async () => {
    const user = userEvent.setup();
    signInAsAdmin();
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
    });

    await screen.findByTestId('vault-setup-init');
    await user.click(screen.getByTestId('vault-init-submit'));
    await screen.findByTestId('vault-setup-shares');
    await user.click(screen.getByTestId('vault-shares-confirm'));
    await user.click(screen.getByTestId('vault-shares-continue'));

    expect(await screen.findByTestId('vault-setup-unseal')).toBeInTheDocument();
  });

  test('unseal form submits a share and clears input on progress', async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u1', username: 'founder', email: 'f@example.com', role: 'platform_admin' });
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: true,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: true,
    });

    const input = await screen.findByTestId('vault-unseal-input');
    await user.type(input, 'my-share-hex');
    await user.click(screen.getByTestId('vault-unseal-submit'));

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/vault/unseal', { share: 'my-share-hex' }),
    );
  });

  test('admin form rejects invalid email via inline error', async () => {
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: false,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: false,
    });

    await screen.findByTestId('vault-setup-admin');
    await user.type(screen.getByTestId('admin-email'), 'not-an-email');
    await user.tab();

    await waitFor(() => {
      expect(screen.getByTestId('admin-email-error')).toBeInTheDocument();
    });
  });
  test("a refused vault init shows the server's reason", async () => {
    const user = userEvent.setup();
    signInAsAdmin();
    renderPage({
      initialized: false,
      sealed: true,
      threshold: 0,
      shares: 0,
      progress: 0,
      hasAdmin: true,
    });
    await screen.findByTestId('vault-setup-init');
    vi.mocked(api.post).mockRejectedValueOnce({
      message: 'Request failed with status code 409',
      response: { status: 409, data: { error: 'the vault is already initialized' } },
    });
    await user.click(screen.getByTestId('vault-init-submit'));

    expect(await screen.findByText('the vault is already initialized')).toBeInTheDocument();
    expect(screen.queryByText(/status code/)).not.toBeInTheDocument();
    expect(screen.queryByTestId('vault-setup-shares')).not.toBeInTheDocument();
  });

  test("a refused unseal share shows the server's reason", async () => {
    useAuthStore
      .getState()
      .setAuth({ id: 'u1', username: 'founder', email: 'f@example.com', role: 'platform_admin' });
    const user = userEvent.setup();
    renderPage({
      initialized: true,
      sealed: true,
      threshold: 1,
      shares: 1,
      progress: 0,
      hasAdmin: true,
    });
    const input = await screen.findByTestId('vault-unseal-input');
    vi.mocked(api.post).mockRejectedValueOnce({
      message: 'Request failed with status code 400',
      response: { status: 400, data: { error: 'the share is not valid hex' } },
    });
    await user.type(input, 'zz');
    await user.click(screen.getByTestId('vault-unseal-submit'));

    expect(await screen.findByText('the share is not valid hex')).toBeInTheDocument();
    expect(screen.queryByText(/status code/)).not.toBeInTheDocument();
  });
});
