import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { CancelDeletionPage, ConfirmDeletionPage, DeletionScheduledPage } from './AccountDeletionPages';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const DUE = '2026-12-19T10:00:00Z';
const KEEP = 'Keep my account';
const CONFIRM = 'Delete my account';

function HashProbe() {
  return <output data-testid="hash">{useLocation().hash}</output>;
}

type Entry = string | { pathname: string; hash?: string; state?: unknown };

function renderAt(entry: Entry) {
  return render(
    <MemoryRouter initialEntries={[entry]}>
      <Routes>
        <Route path="/account/delete/cancel" element={<CancelDeletionPage />} />
        <Route path="/account/delete/confirm" element={<ConfirmDeletionPage />} />
        <Route path="/account/delete/scheduled" element={<DeletionScheduledPage />} />
        <Route path="/login" element={<p>sign-in page</p>} />
      </Routes>
      <HashProbe />
    </MemoryRouter>,
  );
}

describe('CancelDeletionPage', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the mailed token is sent only when the person asks, then the account is back', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'restored' } } as never);
    renderAt({ pathname: '/account/delete/cancel', hash: '#token=tok-cancel' });
    expect(api.post).not.toHaveBeenCalled();
    expect(screen.getByTestId('hash')).toBeEmptyDOMElement();
    await u.click(screen.getByRole('button', { name: KEEP }));
    expect(await screen.findByTestId('deletion-cancelled')).toHaveTextContent(/sign in again/i);
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete/cancel', { token: 'tok-cancel' });
    expect(screen.getByRole('link', { name: 'Sign in' })).toHaveAttribute('href', '/login');
  });

  test('a link without a token says so and offers nothing to press', () => {
    renderAt('/account/delete/cancel');
    expect(screen.getByRole('alert')).toHaveTextContent(/incomplete/i);
    expect(screen.queryByRole('button', { name: KEEP })).not.toBeInTheDocument();
  });

  test('a used or expired link, or a suspended account, shows the reason and no success', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 400, data: { error: 'the link is invalid or has expired' } } });
    renderAt({ pathname: '/account/delete/cancel', hash: '#token=used' });
    await u.click(screen.getByRole('button', { name: KEEP }));
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid or has expired');
    expect(screen.queryByTestId('deletion-cancelled')).not.toBeInTheDocument();
  });

  test('a busy deletion keeps the button so the link can be tried again', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post)
      .mockRejectedValueOnce({ response: { status: 409, data: { error: 'the deletion is stopping a project right now; open the link again in a minute' } } })
      .mockResolvedValueOnce({ data: { status: 'restored' } } as never);
    renderAt({ pathname: '/account/delete/cancel', hash: '#token=tok' });
    await u.click(screen.getByRole('button', { name: KEEP }));
    expect(await screen.findByRole('alert')).toHaveTextContent('in a minute');
    await u.click(screen.getByRole('button', { name: KEEP }));
    expect(await screen.findByTestId('deletion-cancelled')).toBeInTheDocument();
  });
});

describe('ConfirmDeletionPage', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: 'me', username: 'dev', email: 'dev@test.com', role: 'user' }, isAuthenticated: true });
  });

  test('signed in, the person confirms and lands on the scheduled page, signed out', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'pending', dueAt: DUE } } as never);
    renderAt({ pathname: '/account/delete/confirm', hash: '#token=tok-confirm' });
    await u.click(screen.getByRole('button', { name: CONFIRM }));
    expect(await screen.findByTestId('deletion-scheduled')).toHaveTextContent(new Date(DUE).toLocaleString());
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete/confirm', { token: 'tok-confirm' });
    expect(useAuthStore.getState().isAuthenticated).toBe(false);
  });

  test('signed out, it asks to sign in first and sends nothing', () => {
    useAuthStore.setState({ user: null, isAuthenticated: false });
    renderAt({ pathname: '/account/delete/confirm', hash: '#token=tok-confirm' });
    expect(screen.getByTestId('confirm-sign-in-first')).toHaveTextContent(/sign in/i);
    expect(screen.queryByRole('button', { name: CONFIRM })).not.toBeInTheDocument();
  });

  test('a refused token shows the reason and stays signed in', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 400, data: { error: 'the link is invalid or has expired' } } });
    renderAt({ pathname: '/account/delete/confirm', hash: '#token=old' });
    await u.click(screen.getByRole('button', { name: CONFIRM }));
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid or has expired');
    expect(useAuthStore.getState().isAuthenticated).toBe(true);
  });

  test('a link without a token says so', () => {
    renderAt('/account/delete/confirm');
    expect(screen.getByRole('alert')).toHaveTextContent(/incomplete/i);
  });
});

describe('DeletionScheduledPage', () => {
  beforeEach(() => useAuthStore.setState({ user: { id: 'me', username: 'dev', email: 'dev@test.com', role: 'user' }, isAuthenticated: true }));

  test('shows the due date and how to cancel, and drops the ended session', () => {
    renderAt({ pathname: '/account/delete/scheduled', state: { dueAt: DUE, sessionEnded: true } });
    const page = screen.getByTestId('deletion-scheduled');
    expect(page).toHaveTextContent(new Date(DUE).toLocaleString());
    expect(page).toHaveTextContent(/cancel link/i);
    expect(useAuthStore.getState().isAuthenticated).toBe(false);
  });

  test('opened by hand, it leaves a signed-in person signed in', () => {
    renderAt({ pathname: '/account/delete/scheduled', state: { dueAt: DUE } });
    expect(screen.getByTestId('deletion-scheduled')).toBeInTheDocument();
    expect(useAuthStore.getState().isAuthenticated).toBe(true);
  });

  test('without a date it still says how to cancel', () => {
    renderAt('/account/delete/scheduled');
    expect(screen.getByTestId('deletion-scheduled')).toHaveTextContent(/7 days/);
  });
});
