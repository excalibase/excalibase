import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { LoginPage } from './LoginPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import { heldConfirmToken, holdConfirmToken } from '../api/account';

const PASSWORD = ['Login', '7', 'pass'].join('');

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn() },
}));

function renderLogin() {
  return render(
    <MemoryRouter initialEntries={['/login']}>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/" element={<div data-testid="home">HOME</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

describe('sign-in tagline', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.get).mockResolvedValue({ data: { providers: [] } } as never);
  });

  test('shows "You vibe, we care." under the sign-in title', () => {
    renderLogin();
    expect(screen.getByRole('heading', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByText('You vibe, we care.')).toBeInTheDocument();
    expect(screen.queryByText("Your idea, our infrastructure. Let's build.")).toBeNull();
  });
});

describe('sign-in identifier', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().clearAuth();
    vi.mocked(api.get).mockResolvedValue({ data: { providers: [] } } as never);
  });

  test('one field takes a username or an e-mail address', () => {
    renderLogin();
    const field = screen.getByLabelText('Username or e-mail');
    expect(field).toHaveAttribute('autocomplete', 'username');
    expect(field).toHaveAttribute('placeholder', 'you@company.com');
  });

  test('an e-mail address is sent as typed, trimmed', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { user: { id: 'u1', username: 'erin-3fa9c1', email: 'Erin@x.test', role: 'user' } } } as never);
    renderLogin();

    await u.type(screen.getByLabelText('Username or e-mail'), '  Erin@x.test ');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: /sign in/i }));

    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/login', { username: 'Erin@x.test', password: PASSWORD }));
    expect(await screen.findByTestId('home')).toBeInTheDocument();
  });

  test('an unverified sign-in by e-mail prefills the resend form with that address', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 403, data: { code: 'email_not_verified' } } });
    renderLogin();

    await u.type(screen.getByLabelText('Username or e-mail'), ' erin@x.test ');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: /sign in/i }));

    expect(await screen.findByLabelText('Your email')).toHaveValue('erin@x.test');
  });

  test('an unverified sign-in by username leaves the resend address for the user', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 403, data: { code: 'email_not_verified' } } });
    renderLogin();

    await u.type(screen.getByLabelText('Username or e-mail'), 'erin');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: /sign in/i }));

    expect(await screen.findByLabelText('Your email')).toHaveValue('');
  });

  test('a refused sign-in names both identifiers', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 401, data: {} } });
    renderLogin();

    await u.type(screen.getByLabelText('Username or e-mail'), 'erin@x.test');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: /sign in/i }));

    expect(await screen.findByText('Invalid username, e-mail or password')).toBeInTheDocument();
  });

  test('an empty form asks for both fields without a request', async () => {
    const u = userEvent.setup();
    renderLogin();
    await u.click(screen.getByRole('button', { name: /sign in/i }));
    expect(screen.getByText('Username or e-mail and password are required')).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });
});

describe('signing in to finish a change of address', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    sessionStorage.clear();
    useAuthStore.getState().clearAuth();
    vi.mocked(api.get).mockResolvedValue({ data: { providers: [] } } as never);
  });

  test('says why, then goes back to the confirm page instead of home', async () => {
    const u = userEvent.setup();
    holdConfirmToken('abc123');
    vi.mocked(api.post).mockResolvedValue({ data: { user: { id: 'u1', username: 'dev', email: 'dev@x.test', role: 'user' } } } as never);
    render(
      <MemoryRouter initialEntries={['/login']}>
        <Routes>
          <Route path="/login" element={<LoginPage />} />
          <Route path="/" element={<div data-testid="home">HOME</div>} />
          <Route path="/account/email-change/confirm" element={<div data-testid="confirm">CONFIRM</div>} />
        </Routes>
      </MemoryRouter>,
    );
    expect(screen.getByRole('status')).toHaveTextContent(/sign in as the account that asked/i);
    await u.type(screen.getByLabelText('Username or e-mail'), 'dev');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: /sign in/i }));
    expect(await screen.findByTestId('confirm')).toBeInTheDocument();
  });

  test('a sign-in that accepts an invite instead lets the kept link go', async () => {
    const u = userEvent.setup();
    holdConfirmToken('abc123');
    vi.mocked(api.post).mockResolvedValue({ data: { user: { id: 'u1', username: 'dev', email: 'dev@x.test', role: 'user' } } } as never);
    render(
      <MemoryRouter initialEntries={['/login?invite=inv1']}>
        <Routes>
          <Route path="/login" element={<LoginPage />} />
          <Route path="/orgs" element={<div data-testid="orgs">ORGS</div>} />
        </Routes>
      </MemoryRouter>,
    );
    await u.type(screen.getByLabelText('Username or e-mail'), 'dev');
    await u.type(screen.getByLabelText('Password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: /sign in/i }));
    expect(await screen.findByTestId('orgs')).toBeInTheDocument();
    expect(heldConfirmToken()).toBe('');
  });

  test('without a kept link it says nothing about one', () => {
    renderLogin();
    expect(screen.queryByText(/sign in as the account that asked/i)).not.toBeInTheDocument();
  });
});
