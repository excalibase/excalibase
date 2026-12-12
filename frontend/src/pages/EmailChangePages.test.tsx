import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { StrictMode, type ReactElement } from 'react';
import { EmailChangeConfirmPage } from './EmailChangeConfirmPage';
import { EmailChangeRevertPage } from './EmailChangeRevertPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import { heldConfirmToken, holdConfirmToken } from '../api/account';

vi.mock('../api/client', () => ({ api: { post: vi.fn() } }));

const CONFIRM = '/account/email-change/confirm';
const REVERT = '/email-change/revert';

// Shows where the router is, fragment included, so a test can see the token leave the address.
function Where() {
  const { pathname, hash } = useLocation();
  return <span data-testid="where">{pathname + hash}</span>;
}

function renderAt(path: string, page: ReactElement, { strict = false } = {}) {
  const tree = (
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[path]}>
        <Where />
        <Routes>
          <Route path={CONFIRM} element={page} />
          <Route path={REVERT} element={page} />
          <Route path="/login" element={<p>login page</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>
  );
  return render(strict ? <StrictMode>{tree}</StrictMode> : tree);
}

function signedIn(on: boolean) {
  useAuthStore.setState(on
    ? { user: { id: 'u1', username: 'dev', email: 'dev@example.test', role: 'user' }, isAuthenticated: true }
    : { user: null, isAuthenticated: false });
}

beforeEach(() => {
  vi.clearAllMocks();
  sessionStorage.clear();
  signedIn(true);
});

describe('EmailChangeConfirmPage', () => {
  test('posts the token from the fragment and names the new address', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { email: 'new@example.test' } });
    renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />);
    expect(await screen.findByText(/now uses new@example.test/)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/email-change/confirm', { token: 'abc123' });
  });

  test('takes the token out of the address before anything else', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { email: 'new@example.test' } });
    renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />);
    expect(screen.getByTestId('where')).toHaveTextContent(new RegExp(`^${CONFIRM}$`));
    await screen.findByText(/now uses new@example.test/);
    expect(api.post).toHaveBeenCalledWith('/auth/email-change/confirm', { token: 'abc123' });
  });

  test('posts once under StrictMode, whose effects run twice', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { email: 'new@example.test' } });
    renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />, { strict: true });
    expect(await screen.findByText(/now uses new@example.test/)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
  });

  test('signed out, it keeps the token for one sign-in and sends the person to log in', async () => {
    signedIn(false);
    renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />);
    expect(await screen.findByText('login page')).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
    expect(screen.getByTestId('where')).not.toHaveTextContent(/abc123/);
    expect(JSON.stringify(sessionStorage)).toContain('abc123');
    expect(localStorage.getItem('email-change-confirm')).toBeNull();
  });

  test('back from signing in, it posts the kept token once and forgets it', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { email: 'new@example.test' } });
    signedIn(false);
    const first = renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />);
    await screen.findByText('login page');
    first.unmount();
    signedIn(true);
    renderAt(CONFIRM, <EmailChangeConfirmPage />, { strict: true });
    expect(await screen.findByText(/now uses new@example.test/)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/email-change/confirm', { token: 'abc123' });
    expect(api.post).toHaveBeenCalledTimes(1);
    expect(JSON.stringify(sessionStorage)).not.toContain('abc123');
  });

  test('an expired session keeps the token through the sign-in its 401 sends the person to', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 401, data: { error: 'authentication required' } } });
    renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />);
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/email-change/confirm', { token: 'abc123' }));
    await screen.findByRole('alert');
    expect(heldConfirmToken()).toBe('abc123');
  });

  test('a second 401 keeps the hour from when the link was first held', async () => {
    const start = Date.now();
    const clock = vi.spyOn(Date, 'now').mockReturnValue(start);
    try {
      holdConfirmToken('abc123');
      clock.mockReturnValue(start + 55 * 60 * 1000);
      vi.mocked(api.post).mockRejectedValue({ response: { status: 401, data: { error: 'authentication required' } } });
      renderAt(CONFIRM, <EmailChangeConfirmPage />);
      await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/email-change/confirm', { token: 'abc123' }));
      await screen.findByRole('alert');
      clock.mockReturnValue(start + 61 * 60 * 1000);
      expect(heldConfirmToken()).toBe('');
    } finally {
      clock.mockRestore();
    }
  });

  test('a link the server refused or took is not kept', async () => {
    for (const outcome of ['refused', 'taken'] as const) {
      sessionStorage.clear();
      if (outcome === 'refused') vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 400, data: { error: 'the link is invalid or has expired' } } });
      else vi.mocked(api.post).mockResolvedValueOnce({ data: { email: 'new@example.test' } });
      const page = renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />);
      await screen.findByText(outcome === 'refused' ? /signed in as the account that asked/ : /now uses new@example.test/);
      expect(heldConfirmToken()).toBe('');
      page.unmount();
    }
  });

  test('the way back goes to the account security page, which every Studio has', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { email: 'new@example.test' } });
    renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />);
    await screen.findByText(/now uses new@example.test/);
    expect(screen.getByRole('link', { name: /back to your account/i })).toHaveAttribute('href', '/account/security');
  });

  test('a refused link says it works only for the account that asked', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'the link is invalid or has expired' } } });
    renderAt(`${CONFIRM}#token=abc123`, <EmailChangeConfirmPage />);
    expect(await screen.findByRole('alert')).toHaveTextContent(/signed in as the account that asked/);
  });

  test('a link without a token posts nothing', async () => {
    renderAt(CONFIRM, <EmailChangeConfirmPage />);
    expect(await screen.findByRole('alert')).toHaveTextContent(/incomplete/);
    expect(api.post).not.toHaveBeenCalled();
  });
});

describe('EmailChangeRevertPage', () => {
  test('undoes only on a click, then sends the person to choose a password', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'reverted' } });
    renderAt(`${REVERT}#token=def456`, <EmailChangeRevertPage />);
    const button = await screen.findByRole('button', { name: /undo the change/i });
    expect(api.post).not.toHaveBeenCalled();
    await userEvent.click(button);
    expect(api.post).toHaveBeenCalledWith('/auth/email-change/revert', { token: 'def456' });
    expect(await screen.findByRole('link', { name: /choose a new password/i })).toHaveAttribute('href', '/forgot-password');
  });

  test('takes the token out of the address, and still undoes with it', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'reverted' } });
    renderAt(`${REVERT}#token=def456`, <EmailChangeRevertPage />);
    await waitFor(() => expect(screen.getByTestId('where')).toHaveTextContent(new RegExp(`^${REVERT}$`)));
    await userEvent.click(await screen.findByRole('button', { name: /undo the change/i }));
    expect(api.post).toHaveBeenCalledWith('/auth/email-change/revert', { token: 'def456' });
  });

  test('a spent or late link says so', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'the link is invalid or has expired' } } });
    renderAt(`${REVERT}#token=def456`, <EmailChangeRevertPage />);
    await userEvent.click(await screen.findByRole('button', { name: /undo the change/i }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/invalid or has expired/);
  });
});
