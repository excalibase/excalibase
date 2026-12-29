import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { CancelDeletionPage, ConfirmDeletionPage, DeletionScheduledPage } from './AccountDeletionPages';
import { DeleteNowLinkPage } from './AccountDeleteNowPages';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const DUE = '2026-12-19T10:00:00Z';
const KEEP = 'Keep my account';
const CONFIRM = 'Delete my account';
const NOW_CHOICE = 'Delete now instead of waiting';
const NOW_BUTTON = 'Delete my account now';
const NOW_WORDS = /type the words/i;
const PASSWORD = ['Acct', '9', 'pass'].join('');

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
        <Route path="/account/delete/now" element={<DeleteNowLinkPage />} />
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
    // The databases and apps stay paused after a cancel: the page says so and how to start them.
    expect(screen.getByTestId('deletion-cancelled')).toHaveTextContent('Your databases and apps were paused for the deletion and do not start by themselves. After you sign in, open the project, press Resume database, then start the apps that were running with one button. A project without a database has only the button.');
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

  test('a delete-now link says the backups go for good, and ends on the deleting page', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'deleting', dueAt: DUE } } as never);
    renderAt({ pathname: '/account/delete/confirm', hash: '#now=1&token=tok-confirm' });
    expect(screen.getByTestId('confirm-delete-now')).toHaveTextContent(/backups.*cannot be brought back/i);
    expect(screen.queryByText(/grace period/i)).not.toBeInTheDocument();
    await u.click(screen.getByRole('button', { name: CONFIRM }));
    expect(await screen.findByTestId('deletion-now')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete/confirm', { token: 'tok-confirm' });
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

describe('CancelDeletionPage: delete now during the 7 days', () => {
  beforeEach(() => vi.clearAllMocks());

  // The form asks the server first whether this account can still be mailed, so every test answers that.
  async function openNowForm(u: ReturnType<typeof userEvent.setup>, noMail = false) {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { noMail } } as never);
    renderAt({ pathname: '/account/delete/cancel', hash: '#token=tok-cancel' });
    await u.click(await screen.findByRole('button', { name: NOW_CHOICE }));
    await screen.findByTestId('delete-now-what-happens');
  }

  test('keeping the account is still the first choice, and delete now sends nothing until the words are typed', async () => {
    const u = userEvent.setup();
    await openNowForm(u);
    expect(screen.getByRole('button', { name: KEEP })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: NOW_BUTTON })).toBeDisabled();
    await u.type(screen.getByLabelText(NOW_WORDS), 'delete');
    expect(screen.getByRole('button', { name: NOW_BUTTON })).toBeDisabled();
    expect(api.post).toHaveBeenCalledTimes(1);
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete/now', { token: 'tok-cancel', check: true });
  });

  test('an account that can be mailed is told a passwordless one confirms by link', async () => {
    const u = userEvent.setup();
    await openNowForm(u);
    expect(screen.getByTestId('delete-now-what-happens')).toHaveTextContent(/at once.*no way back.*we email you a link/i);
  });

  // Its address is already unreadable (EXC-1134): no second link and no closing mail, so neither is promised.
  test('an account that cannot be mailed is told it goes at once, and no mail is promised', async () => {
    const u = userEvent.setup();
    await openNowForm(u, true);
    expect(screen.getByTestId('delete-now-what-happens')).toHaveTextContent('This deletes your account, your projects and their backups at once. It cannot be undone.');
    expect(screen.getByTestId('delete-now-what-happens')).not.toHaveTextContent(/email you/i);
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'deleting' } } as never);
    await u.type(screen.getByLabelText(NOW_WORDS), 'delete now');
    await u.click(screen.getByRole('button', { name: NOW_BUTTON }));
    expect(await screen.findByTestId('deletion-now-started')).not.toHaveTextContent(/email you/i);
  });

  test('the cancel token, the typed words and the password go together, then the page says it is going', async () => {
    const u = userEvent.setup();
    await openNowForm(u);
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'deleting' } } as never);
    await u.type(screen.getByLabelText('Your password'), PASSWORD);
    await u.type(screen.getByLabelText(NOW_WORDS), 'Delete Now');
    await u.click(screen.getByRole('button', { name: NOW_BUTTON }));
    expect(await screen.findByTestId('deletion-now-started')).toHaveTextContent(/cannot be undone|no way back/i);
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete/now', { token: 'tok-cancel', confirmNow: 'Delete Now', password: PASSWORD });
  });

  test('an account with no password is told to open the link we mail it', async () => {
    const u = userEvent.setup();
    await openNowForm(u);
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'confirm_by_email' } } as never);
    await u.type(screen.getByLabelText(NOW_WORDS), 'delete now');
    await u.click(screen.getByRole('button', { name: NOW_BUTTON }));
    expect(await screen.findByTestId('deletion-now-mailed')).toHaveTextContent(/30 minutes/);
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete/now', { token: 'tok-cancel', confirmNow: 'delete now' });
  });

  test('a wrong password shows the reason and keeps the account', async () => {
    const u = userEvent.setup();
    await openNowForm(u);
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 403, data: { error: 'incorrect password' } } });
    await u.type(screen.getByLabelText('Your password'), 'nope');
    await u.type(screen.getByLabelText(NOW_WORDS), 'delete now');
    await u.click(screen.getByRole('button', { name: NOW_BUTTON }));
    expect(await screen.findByRole('alert')).toHaveTextContent('incorrect password');
    expect(screen.queryByTestId('deletion-now-started')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: KEEP })).toBeInTheDocument();
  });

  test('a link without a token offers neither choice', () => {
    renderAt('/account/delete/cancel');
    expect(screen.getByRole('alert')).toHaveTextContent(/incomplete/i);
    expect(screen.queryByRole('button', { name: NOW_CHOICE })).not.toBeInTheDocument();
  });
});

describe('DeleteNowLinkPage', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the second mailed link deletes only when the person presses the button', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'deleting' } } as never);
    renderAt({ pathname: '/account/delete/now', hash: '#token=tok-link' });
    const button = await screen.findByRole('button', { name: 'Delete the account now' });
    expect(api.post).not.toHaveBeenCalled();
    expect(screen.getByTestId('hash')).toBeEmptyDOMElement();
    await u.click(button);
    expect(await screen.findByTestId('deletion-now-started')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete/now', { confirmToken: 'tok-link' });
  });

  test('an expired link shows the reason and no success', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 400, data: { error: 'the link is invalid or has expired' } } });
    renderAt({ pathname: '/account/delete/now', hash: '#token=old' });
    await u.click(await screen.findByRole('button', { name: 'Delete the account now' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid or has expired');
    expect(screen.queryByTestId('deletion-now-started')).not.toBeInTheDocument();
  });

  test('a link without a token says so', () => {
    renderAt('/account/delete/now');
    expect(screen.getByRole('alert')).toHaveTextContent(/incomplete/i);
    expect(screen.queryByRole('button', { name: 'Delete the account now' })).not.toBeInTheDocument();
  });
});

describe('DeletionScheduledPage after delete now', () => {
  test('says the account is going now, with no date and no cancel link', () => {
    renderAt({ pathname: '/account/delete/scheduled', state: { deleteNow: true, sessionEnded: true } });
    const page = screen.getByTestId('deletion-now');
    expect(page).toHaveTextContent(/being deleted now/i);
    expect(page).not.toHaveTextContent(/cancel link/i);
  });
});
