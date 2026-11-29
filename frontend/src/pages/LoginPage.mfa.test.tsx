import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { LoginPage } from './LoginPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

const PASSWORD = ['Login', '8', 'pass'].join('');
const user = { id: 'u1', username: 'dev', email: 'dev@x.test', role: 'user' };

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function renderLogin(path = '/login') {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/" element={<div data-testid="home">HOME</div>} />
        <Route path="/orgs" element={<div data-testid="orgs">ORGS</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

async function enterPassword() {
  const u = userEvent.setup();
  await u.type(screen.getByLabelText('Username or e-mail'), 'dev');
  await u.type(screen.getByLabelText('Password'), PASSWORD);
  await u.click(screen.getByRole('button', { name: /sign in/i }));
  return u;
}

describe('sign-in with the second step', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().clearAuth();
    vi.mocked(api.get).mockResolvedValue({ data: { providers: [] } } as never);
  });

  test('a right password for an account with two-step asks for the code and signs nobody in yet', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { mfaRequired: true, mfaToken: 'interim', expiresIn: 300 } } as never);
    renderLogin();
    await enterPassword();

    expect(await screen.findByTestId('second-step')).toBeInTheDocument();
    expect(useAuthStore.getState().isAuthenticated).toBe(false);
    expect(screen.queryByTestId('home')).not.toBeInTheDocument();
  });

  test('the code finishes the sign-in', async () => {
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { mfaRequired: true, mfaToken: 'interim', expiresIn: 300 } } as never)
      .mockResolvedValueOnce({ data: { user } } as never);
    renderLogin();
    const u = await enterPassword();

    await u.type(await screen.findByLabelText('Code'), '123456');
    await u.click(screen.getByRole('button', { name: 'Verify' }));

    expect(await screen.findByTestId('home')).toBeInTheDocument();
    expect(api.post).toHaveBeenLastCalledWith('/auth/login/mfa', { mfaToken: 'interim', code: '123456' });
    expect(useAuthStore.getState().user).toEqual(user);
  });

  test('an invite is accepted after the second step', async () => {
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { mfaRequired: true, mfaToken: 'interim', expiresIn: 300 } } as never)
      .mockResolvedValueOnce({ data: { user } } as never)
      .mockResolvedValueOnce({ data: {} } as never);
    renderLogin('/login?invite=tok');
    const u = await enterPassword();

    await u.type(await screen.findByLabelText('Code'), '123456');
    await u.click(screen.getByRole('button', { name: 'Verify' }));

    expect(await screen.findByTestId('orgs')).toBeInTheDocument();
    expect(api.post).toHaveBeenLastCalledWith('/orgs/invites/accept', { token: 'tok' });
  });

  test('a refused invite after the second step goes back to the form with its reason', async () => {
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { mfaRequired: true, mfaToken: 'interim', expiresIn: 300 } } as never)
      .mockResolvedValueOnce({ data: { user } } as never)
      .mockRejectedValueOnce({ response: { data: { error: 'invite expired' } } });
    renderLogin('/login?invite=tok');
    const u = await enterPassword();

    await u.type(await screen.findByLabelText('Code'), '123456');
    await u.click(screen.getByRole('button', { name: 'Verify' }));

    await waitFor(() => expect(screen.getByText('invite expired')).toBeInTheDocument());
  });

  test('an account without two-step signs in as before', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { user } } as never);
    renderLogin();
    await enterPassword();
    expect(await screen.findByTestId('home')).toBeInTheDocument();
    expect(screen.queryByTestId('second-step')).not.toBeInTheDocument();
  });
});
