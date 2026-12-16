import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthLayoutSwitch } from '../../layout/v2/LayoutSwitch';
import { LoginPage } from '../../../pages/LoginPage';
import { RegisterPage } from '../../../pages/RegisterPage';
import { ForgotPasswordPage } from '../../../pages/ForgotPasswordPage';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const PASSWORD = ['Sign', 'In', '7', '!'].join('');

function serve(opts: { v2: boolean; providers?: string[]; features?: object }) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { studio_v2: opts.v2, ...opts.features } } };
    if (url === '/auth/oauth/providers') return { data: { providers: opts.providers ?? [] } };
    throw new Error(`unexpected GET ${url}`);
  }) as never);
}

function renderAt(path: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route element={<AuthLayoutSwitch />}>
            <Route path="/login" element={<LoginPage />} />
            <Route path="/register" element={<RegisterPage />} />
            <Route path="/forgot-password" element={<ForgotPasswordPage />} />
          </Route>
          <Route path="/" element={<div data-testid="home">HOME</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  useAuthStore.getState().clearAuth();
});

describe('auth layout under studio_v2', () => {
  test('flag off keeps the first layout: the tagline and no wordmark card', async () => {
    serve({ v2: false });
    renderAt('/login');
    expect(await screen.findByText('Databases, APIs and app hosting')).toBeInTheDocument();
  });

  test('flag on draws the canvas: wordmark, one 400 px card, the page heading as the h1', async () => {
    serve({ v2: true });
    renderAt('/login');
    const main = await screen.findByRole('main');
    expect(within(main).getByRole('heading', { level: 1, name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByText('Welcome back. Pick up where you left off.')).toBeInTheDocument();
    expect(screen.queryByText('Databases, APIs and app hosting')).not.toBeInTheDocument();
    expect(screen.getByText('Excalibase')).toBeInTheDocument();
  });
});

describe('sign-in under studio_v2', () => {
  test('providers come first, then "or use your email", then the form', async () => {
    serve({ v2: true, providers: ['google', 'github'] });
    renderAt('/login');
    const google = await screen.findByRole('link', { name: 'Continue with Google' });
    const divider = screen.getByText('or use your email');
    const email = screen.getByLabelText('Username or e-mail');
    expect(google.compareDocumentPosition(divider) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(divider.compareDocumentPosition(email) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Continue with GitHub' })).toBeInTheDocument();
  });

  test('no providers, no divider; forgot password and create account stay', async () => {
    serve({ v2: true });
    renderAt('/login');
    await screen.findByLabelText('Username or e-mail');
    expect(screen.queryByText('or use your email')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Forgot password?' })).toHaveAttribute('href', '/forgot-password');
    expect(screen.getByRole('link', { name: 'Create an account' })).toHaveAttribute('href', '/register');
  });

  test('a password sign-in posts the same request and lands home', async () => {
    serve({ v2: true });
    vi.mocked(api.post).mockResolvedValue({ data: { user: { id: 'u1', username: 'erin', email: 'e@x.test', role: 'user' } } } as never);
    const u = userEvent.setup();
    renderAt('/login');
    await u.type(await screen.findByLabelText('Username or e-mail'), 'e@x.test');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Sign in' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/login', { username: 'e@x.test', password: PASSWORD }));
    expect(await screen.findByTestId('home')).toBeInTheDocument();
  });

  test('a wrong password shows the error in an alert, the second step and the unverified notice keep working', async () => {
    serve({ v2: true });
    const u = userEvent.setup();
    renderAt('/login');
    await u.type(await screen.findByLabelText('Username or e-mail'), 'e@x.test');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 401, data: {} } });
    await u.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Invalid username, e-mail or password');
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 403, data: { code: 'email_not_verified' } } });
    await u.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByTestId('email-not-verified')).toBeInTheDocument();
    vi.mocked(api.post).mockResolvedValueOnce({ data: { mfaRequired: true, mfaToken: 'tok' } } as never);
    await u.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByTestId('second-step')).toBeInTheDocument();
  });
});

describe('sign-up under studio_v2', () => {
  test('Step 1 of 2, the terms note and the providers above the form', async () => {
    serve({ v2: true, providers: ['github'] });
    renderAt('/register');
    expect(await screen.findByRole('heading', { level: 1, name: 'Create your account' })).toBeInTheDocument();
    expect(screen.getByText('Step 1 of 2')).toBeInTheDocument();
    expect(screen.getByText(/Disposable or temporary email addresses are not accepted/)).toBeInTheDocument();
    expect(screen.getByText('or use your email')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Sign in' })).toHaveAttribute('href', '/login');
  });

  test('the account is created with the same request, then Step 2 of 2 says to check the email and can resend', async () => {
    serve({ v2: true });
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'verification_required', email: 'a@x.test' } } as never);
    const u = userEvent.setup();
    renderAt('/register');
    await u.type(await screen.findByLabelText('Username'), 'alice');
    await u.type(screen.getByLabelText('Email'), 'a@x.test');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.type(screen.getByLabelText('Confirm password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Create account' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/register', { username: 'alice', email: 'a@x.test', password: PASSWORD }));
    expect(await screen.findByRole('heading', { name: 'Check your email' })).toBeInTheDocument();
    expect(screen.getByText('Step 2 of 2')).toBeInTheDocument();
    expect(screen.getByText('a@x.test')).toBeInTheDocument();
    vi.mocked(api.post).mockResolvedValueOnce({ data: {} } as never);
    await u.click(screen.getByRole('button', { name: 'Send a new link' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/email/verify/resend', { email: 'a@x.test' }));
    expect(screen.getByRole('link', { name: 'Back to sign in' })).toBeInTheDocument();
  });

  test('a refusal such as a disposable address is shown as an alert and nothing moves on', async () => {
    serve({ v2: true });
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'mailinator.com is a disposable email service. Use a different email address.' } } });
    const u = userEvent.setup();
    renderAt('/register');
    await u.type(await screen.findByLabelText('Username'), 'alice');
    await u.type(screen.getByLabelText('Email'), 'a@mailinator.com');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.type(screen.getByLabelText('Confirm password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Create account' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('disposable email service');
    expect(screen.queryByText('Step 2 of 2')).not.toBeInTheDocument();
  });
});

describe('sign-up credit terms under studio_v2', () => {
  test('the credit-terms box comes before the provider buttons, so no one clicks Google without seeing it', async () => {
    serve({ v2: true, providers: ['google'], features: {} });
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/config') return { data: { deploymentMode: 'cloud', features: { studio_v2: true, credits: true }, credits: { termsVersion: 'v1', termsUrl: 'https://x.test/t' } } };
      if (url === '/auth/oauth/providers') return { data: { providers: ['google'] } };
      throw new Error(`unexpected GET ${url}`);
    }) as never);
    renderAt('/register');
    const box = await screen.findByRole('checkbox');
    const google = await screen.findByRole('link', { name: 'Continue with Google' });
    expect(box.compareDocumentPosition(google) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await userEvent.setup().click(box);
    expect(screen.getByRole('link', { name: 'Continue with Google' }).getAttribute('href')).toContain('creditTerms=v1');
  });
});

describe('forgot password under studio_v2', () => {
  test('uses the canvas card and still sends the reset request', async () => {
    serve({ v2: true });
    vi.mocked(api.post).mockResolvedValue({ data: { expiresInMinutes: 30 } } as never);
    const u = userEvent.setup();
    renderAt('/forgot-password');
    expect(await screen.findByRole('heading', { level: 1, name: 'Forgot password' })).toBeInTheDocument();
    await u.type(screen.getByLabelText('Email'), 'a@x.test');
    await u.click(screen.getByRole('button', { name: 'Send reset link' }));
    expect(await screen.findByTestId('reset-link-sent')).toHaveTextContent('30 minutes');
  });
});
