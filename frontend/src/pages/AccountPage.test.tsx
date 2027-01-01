import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AccountPage } from './AccountPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const answers: Promise<unknown>[] = [];

// Waits for every answer the mocked API has given and for the screen to take them in, so an
// assertion that something is absent cannot pass just because nothing has loaded yet.
async function settle() {
  await act(async () => {
    await Promise.allSettled(answers);
    await new Promise((resolve) => setTimeout(resolve, 20));
  });
}

interface Setup {
  readonly twoStep?: boolean | null;
  readonly pending?: { newEmail: string; expiresAt: string } | null;
}

function answerFor(url: string, me: Record<string, unknown> | null, setup: Setup): unknown {
  if (url === '/auth/me' && me !== null) return { id: 'u1', username: 'dev', email: 'dev@example.test', role: 'user', ...me };
  if (url === '/auth/mfa/' && setup.twoStep !== null) return { enabled: setup.twoStep ?? false };
  if (url === '/auth/email-change') return { pending: setup.pending ?? null };
  if (url === '/auth/email-change/undone') return { undone: null };
  if (url === '/auth/sessions/') return { sessions: [{ id: 'aaaaaaaa-0000-4000-8000-000000000001', method: 'login', createdAt: '2026-12-12T08:00:00Z', current: true }] };
  if (url === '/config') return { deploymentMode: 'cloud', features: {} };
  return undefined;
}

function renderPage(me: Record<string, unknown> | null = { emailVerifiedAt: '2026-11-01T00:00:00Z' }, setup: Setup = {},
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  answers.length = 0;
  useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'dev@example.test', role: 'user' }, isAuthenticated: true });
  vi.mocked(api.get).mockImplementation((url: string) => {
    const data = answerFor(url, me, setup);
    const answer = data === undefined ? Promise.reject(new Error(`unexpected GET ${url}`)) : Promise.resolve({ data });
    answers.push(answer);
    return answer as never;
  });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter><AccountPage /></MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => { vi.clearAllMocks(); });

describe('AccountPage', () => {
  test('shows the profile from the signed-in account', async () => {
    renderPage();
    expect(await screen.findByRole('heading', { name: 'Account' })).toBeInTheDocument();
    expect(await screen.findByDisplayValue('dev@example.test')).toHaveAttribute('readonly');
    expect(screen.getByDisplayValue('dev')).toHaveAttribute('readonly');
    expect(screen.getByDisplayValue('user')).toHaveAttribute('readonly');
  });

  test('carries the sections of the old account security page: two-step, sessions, no separate link', async () => {
    renderPage();
    expect(await screen.findByRole('button', { name: 'Set up two-step sign-in' })).toBeInTheDocument();
    expect(await screen.findByRole('region', { name: 'Sessions' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /account security/i })).not.toBeInTheDocument();
  });

  test('a verified address offers no verification mail', async () => {
    renderPage();
    expect(await screen.findByText('Verified')).toBeInTheDocument();
    await settle();
    expect(screen.queryByRole('button', { name: /send verification email/i })).not.toBeInTheDocument();
  });

  test('an unverified address can ask for a verification mail', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'sent' } });
    renderPage({ emailVerifiedAt: undefined });
    await userEvent.click(await screen.findByRole('button', { name: /send verification email/i }));
    expect(api.post).toHaveBeenCalledWith('/email/verify/send');
    expect(await screen.findByText(/verification email is on its way/i)).toBeInTheDocument();
  });

  test('a failed verification mail says so', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 429 } });
    renderPage({ emailVerifiedAt: undefined });
    await userEvent.click(await screen.findByRole('button', { name: /send verification email/i }));
    expect(await screen.findByText(/too many/i)).toBeInTheDocument();
  });

  test('a verification mail that met a break says what the server says, not that it was not sent', async () => {
    const words = 'the connection to the database was lost; check whether the change was applied before repeating it';
    vi.mocked(api.post).mockRejectedValue({ response: { status: 503, data: { error: words } } });
    renderPage({ emailVerifiedAt: undefined });
    await userEvent.click(await screen.findByRole('button', { name: /send verification email/i }));
    expect(await screen.findByText(words)).toBeInTheDocument();
    expect(screen.queryByText(/could not send/i)).not.toBeInTheDocument();
  });

  test('a forgotten password still goes through the emailed reset link', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { expiresInMinutes: 30 } });
    renderPage();
    await screen.findByText('Verified');
    await userEvent.click(screen.getByRole('button', { name: /email me a reset link/i }));
    expect(api.post).toHaveBeenCalledWith('/email/reset/send', { email: 'dev@example.test' });
    expect(await screen.findByText(/expires in 30 minutes/i)).toBeInTheDocument();
  });

  test('changes the password with the current one, and asks for no code while two-step is off', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { accessTokensRevoked: 2 } });
    renderPage();
    const form = await screen.findByRole('form', { name: /change password/i });
    await settle();
    expect(screen.queryByLabelText(/authenticator/i)).not.toBeInTheDocument();
    await userEvent.type(screen.getByLabelText('Current password'), 'Old-pass-1');
    await userEvent.type(screen.getByLabelText('New password'), 'New-pass-12');
    await userEvent.type(screen.getByLabelText('New password again'), 'New-pass-12');
    await userEvent.click(within(form).getByRole('button', { name: /change password/i }));
    expect(api.post).toHaveBeenCalledWith('/auth/password', { currentPassword: 'Old-pass-1', newPassword: 'New-pass-12', revokeAccessKeys: true });
    expect(await screen.findByText(/2 access keys were revoked/i)).toBeInTheDocument();
  });

  test('with two-step on, the code goes with the password change', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { accessTokensRevoked: 0 } });
    renderPage(undefined, { twoStep: true });
    const form = await screen.findByRole('form', { name: /change password/i });
    await userEvent.type(screen.getByLabelText('Current password'), 'Old-pass-1');
    await userEvent.type(screen.getByLabelText('New password'), 'New-pass-12');
    await userEvent.type(screen.getByLabelText('New password again'), 'New-pass-12');
    await userEvent.type(within(form).getByLabelText(/authenticator/i), '123456');
    await userEvent.click(screen.getByRole('checkbox', { name: /revoke my access keys/i }));
    await userEvent.click(within(form).getByRole('button', { name: /change password/i }));
    expect(api.post).toHaveBeenCalledWith('/auth/password', { currentPassword: 'Old-pass-1', newPassword: 'New-pass-12', revokeAccessKeys: false, code: '123456' });
  });

  test('mismatched new passwords are never sent', async () => {
    renderPage();
    const form = await screen.findByRole('form', { name: /change password/i });
    await userEvent.type(screen.getByLabelText('Current password'), 'Old-pass-1');
    await userEvent.type(screen.getByLabelText('New password'), 'New-pass-12');
    await userEvent.type(screen.getByLabelText('New password again'), 'New-pass-13');
    await userEvent.click(within(form).getByRole('button', { name: /change password/i }));
    expect(await within(form).findByRole('alert')).toHaveTextContent(/do not match/i);
    expect(api.post).not.toHaveBeenCalled();
  });

  test('an account with no password is pointed at the reset link', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'no password', code: 'use_reset_link' } } });
    renderPage();
    const form = await screen.findByRole('form', { name: /change password/i });
    await userEvent.type(screen.getByLabelText('Current password'), 'x');
    await userEvent.type(screen.getByLabelText('New password'), 'New-pass-12');
    await userEvent.type(screen.getByLabelText('New password again'), 'New-pass-12');
    await userEvent.click(within(form).getByRole('button', { name: /change password/i }));
    expect(await within(form).findByRole('alert')).toHaveTextContent(/no password yet/i);
  });

  test('asks to move to a new address, then shows the change as pending', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'pending' } });
    const view = renderPage();
    const form = await screen.findByRole('form', { name: /change email/i });
    await userEvent.type(within(form).getByLabelText('New email address'), 'new@example.test');
    await userEvent.type(within(form).getByLabelText('Password'), 'Old-pass-1');
    vi.mocked(api.get).mockImplementation((url: string) =>
      Promise.resolve({ data: answerFor(url, {}, { pending: { newEmail: 'new@example.test', expiresAt: '2026-12-11T10:00:00Z' } }) }) as never);
    await userEvent.click(within(form).getByRole('button', { name: /change email/i }));
    expect(api.post).toHaveBeenCalledWith('/auth/email-change', { newEmail: 'new@example.test', password: 'Old-pass-1' });
    expect(await screen.findByTestId('email-change-pending')).toHaveTextContent('new@example.test');
    view.unmount();
  });

  test('a pending change can be cancelled', async () => {
    vi.mocked(api.delete).mockResolvedValue({ data: { cancelled: true } });
    renderPage(undefined, { pending: { newEmail: 'new@example.test', expiresAt: '2026-12-11T10:00:00Z' } });
    await userEvent.click(await screen.findByRole('button', { name: /cancel the change/i }));
    expect(api.delete).toHaveBeenCalledWith('/auth/email-change');
  });

  test('without the two-step status the change forms stay hidden and say why', async () => {
    renderPage(undefined, { twoStep: null });
    expect(await screen.findByText(/could not load your sign-in settings/i)).toBeInTheDocument();
    await settle();
    expect(screen.queryByRole('form', { name: /change password/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('form', { name: /change email/i })).not.toBeInTheDocument();
    // What needs no proof stays: the emailed link for a forgotten password and the verification mail.
    expect(screen.getByRole('button', { name: /email me a reset link/i })).toBeInTheDocument();
  });

  test('a rate-limited reset request says to wait', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 429 } });
    renderPage();
    await userEvent.click(await screen.findByRole('button', { name: /email me a reset link/i }));
    expect(await screen.findByText(/wait a while/i)).toBeInTheDocument();
  });

  test('a failed profile read still shows the account from sign-in', async () => {
    renderPage(null);
    expect(await screen.findByDisplayValue('dev@example.test')).toBeInTheDocument();
  });

  test('access keys are one link away', async () => {
    renderPage();
    expect(await screen.findByRole('link', { name: /manage access keys/i })).toHaveAttribute('href', '/account/tokens');
  });

  test('reads two-step afresh, so a status cached before it was turned on cannot hide the code field', async () => {
    // As in the app: answers stay fresh for a minute, and this one was read before two-step went on.
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
    client.setQueryData(['studio-mfa'], false);
    renderPage(undefined, { twoStep: true }, client);
    expect(screen.queryByRole('form', { name: /change password/i })).not.toBeInTheDocument();
    const form = await screen.findByRole('form', { name: /change password/i });
    expect(within(form).getByLabelText(/authenticator/i)).toBeInTheDocument();
    expect(api.get).toHaveBeenCalledWith('/auth/mfa/');
  });
});
