import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { OAuthCompletePage } from './OAuthCompletePage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import { heldConfirmToken, holdConfirmToken } from '../api/account';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const user = { id: 'u1', username: 'dev', email: 'dev@x.test', role: 'user' };

function ArrivedWith() {
  return <div data-testid="orgs">{JSON.stringify(useLocation().state)}</div>;
}

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/oauth/complete" element={<OAuthCompletePage />} />
        <Route path="/" element={<div data-testid="home">HOME</div>} />
        <Route path="/orgs" element={<ArrivedWith />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe('provider sign-in with the second step', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().clearAuth();
  });

  test('asks for the code and does not read the account, which has no session yet', async () => {
    renderAt('/oauth/complete?mfa=required');
    expect(await screen.findByTestId('second-step')).toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalled();
    expect(useAuthStore.getState().isAuthenticated).toBe(false);
  });

  test('the code, sent without a token, finishes the sign-in', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { user } } as never);
    renderAt('/oauth/complete?mfa=required&joined=1');

    await u.type(await screen.findByLabelText('Code'), '123456');
    await u.click(screen.getByRole('button', { name: 'Verify' }));

    expect(await screen.findByTestId('orgs')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/login/mfa', { code: '123456' });
    await waitFor(() => expect(useAuthStore.getState().user).toEqual(user));
  });

  test('what the provider sign-in held back is reported by the code step: a joined org opens the org list', async () => {
    const u = userEvent.setup();
    holdConfirmToken('abc123');
    vi.mocked(api.post).mockResolvedValue({ data: { user, outcome: { joined: '1' } } } as never);
    renderAt('/oauth/complete?mfa=required');
    await u.type(await screen.findByLabelText('Code'), '123456');
    await u.click(screen.getByRole('button', { name: 'Verify' }));
    expect(await screen.findByTestId('orgs')).toBeInTheDocument();
    // The sign-in was for the invite, not a change of address.
    expect(heldConfirmToken()).toBe('');
  });

  test('an invite the code step refused is told to the org list', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { user, outcome: { invite_error: 'invite_invalid' } } } as never);
    renderAt('/oauth/complete?mfa=required');
    await u.type(await screen.findByLabelText('Code'), '123456');
    await u.click(screen.getByRole('button', { name: 'Verify' }));
    expect(await screen.findByTestId('orgs')).toHaveTextContent('{"inviteError":"invite_invalid"}');
  });

  test('without the flag the page reads the account as before', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: user } as never);
    renderAt('/oauth/complete');
    expect(await screen.findByTestId('home')).toBeInTheDocument();
    expect(screen.queryByTestId('second-step')).not.toBeInTheDocument();
  });
});

describe('provider sign-in to finish a change of address', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    sessionStorage.clear();
    useAuthStore.getState().clearAuth();
  });

  test('goes back to the confirm page instead of home', async () => {
    holdConfirmToken('abc123');
    vi.mocked(api.get).mockResolvedValue({ data: user } as never);
    render(
      <MemoryRouter initialEntries={['/oauth/complete']}>
        <Routes>
          <Route path="/oauth/complete" element={<OAuthCompletePage />} />
          <Route path="/" element={<div data-testid="home">HOME</div>} />
          <Route path="/account/email-change/confirm" element={<div data-testid="confirm">CONFIRM</div>} />
        </Routes>
      </MemoryRouter>,
    );
    expect(await screen.findByTestId('confirm')).toBeInTheDocument();
  });

  test('a provider sign-in that joined an org lets the kept link go', async () => {
    holdConfirmToken('abc123');
    vi.mocked(api.get).mockResolvedValue({ data: user } as never);
    render(
      <MemoryRouter initialEntries={['/oauth/complete?joined=1']}>
        <Routes>
          <Route path="/oauth/complete" element={<OAuthCompletePage />} />
          <Route path="/orgs" element={<div data-testid="orgs">ORGS</div>} />
        </Routes>
      </MemoryRouter>,
    );
    expect(await screen.findByTestId('orgs')).toBeInTheDocument();
    expect(heldConfirmToken()).toBe('');
  });
});
