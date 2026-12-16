import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { OPEN_PREVIEW } from '../components/account/deletionFixtures';
import { AccountSecurityPage } from './AccountSecurityPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));
vi.mock('qrcode', () => ({ toDataURL: vi.fn().mockResolvedValue('data:image/png;base64,AAAA') }));

const PASSWORD = ['Acct', '9', 'pass'].join('');
const CODE_FIELD = 'Code from your authenticator app';
const ENROLLMENT = { secret: 'JBSWY3DPEHPK3PXP', otpauthUri: 'otpauth://totp/Excalibase:dev?secret=JBSWY3DPEHPK3PXP' };

const SESSIONS = { sessions: [{ id: 'aaaaaaaa-0000-4000-8000-000000000001', method: 'login', createdAt: '2026-12-12T08:00:00Z', current: true }] };

function renderPage(enabled: boolean | 'fail', features: Record<string, boolean> = {}) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features } } as never;
    if (url === '/auth/account/deletion-preview') return { data: OPEN_PREVIEW } as never;
    if (url === '/auth/email-change') return { data: { pending: null } } as never;
    if (url === '/auth/sessions/') return { data: SESSIONS } as never;
    if (url === '/auth/email-change/undone') return { data: { undone: null } } as never;
    if (enabled === 'fail') throw new Error('down');
    return { data: enabled ? { enabled, recoveryCodesLeft: 8 } : { enabled } } as never;
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(<QueryClientProvider client={client}><MemoryRouter><AccountSecurityPage /></MemoryRouter></QueryClientProvider>);
  return { ...view, client };
}

describe('AccountSecurityPage', () => {
  beforeEach(() => vi.clearAllMocks());

  test('an account without two-step is offered set-up, not forced into it; the button waits for the password', async () => {
    renderPage(false);
    expect(await screen.findByRole('button', { name: 'Set up two-step sign-in' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Turn off' })).not.toBeInTheDocument();
    expect(api.get).toHaveBeenCalledWith('/auth/mfa/');
  });

  test('set-up shows the QR code and key, a first code turns it on and the recovery codes show once', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: ENROLLMENT } as never)
      .mockResolvedValueOnce({ data: { recoveryCodes: ['AAAAA-BBBBB', 'CCCCC-DDDDD'] } } as never);
    renderPage(false);

    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Set up two-step sign-in' }));
    expect(await screen.findByAltText('QR code for your authenticator app')).toBeInTheDocument();
    expect(screen.getByTestId('enroll-secret')).toHaveTextContent(ENROLLMENT.secret);

    await u.type(screen.getByLabelText('Code from the app'), '123456');
    await u.click(screen.getByRole('button', { name: 'Turn on' }));

    const codes = await screen.findByTestId('recovery-codes');
    expect(codes).toHaveTextContent('AAAAA-BBBBB');
    expect(api.post).toHaveBeenCalledWith('/auth/mfa/enroll', { password: PASSWORD });
    expect(api.post).toHaveBeenLastCalledWith('/auth/mfa/enroll/confirm', { password: PASSWORD, code: '123456' });

    await u.click(screen.getByRole('button', { name: 'I saved them' }));
    expect(screen.queryByTestId('recovery-codes')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Turn off' })).toBeInTheDocument();
  });

  test('a wrong first code shows the reason and keeps set-up open', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: ENROLLMENT } as never)
      .mockRejectedValueOnce({ response: { status: 400, data: { error: 'invalid code' } } });
    renderPage(false);

    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Set up two-step sign-in' }));
    await u.type(await screen.findByLabelText('Code from the app'), '000000');
    await u.click(screen.getByRole('button', { name: 'Turn on' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('invalid code');
    expect(screen.getByTestId('enroll-secret')).toBeInTheDocument();
  });

  test('a set-up that cannot start says so', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 503, data: { error: 'two-step sign-in is unavailable' } } });
    renderPage(false);
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Set up two-step sign-in' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('unavailable');
  });

  test('turning it off needs a code, and a refused one leaves it on', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post)
      .mockRejectedValueOnce({ response: { status: 400, data: { error: 'invalid code' } } })
      .mockResolvedValueOnce({ data: { enabled: false } } as never);
    renderPage(true);

    const turnOff = await screen.findByRole('button', { name: 'Turn off' });
    expect(turnOff).toBeDisabled();
    await u.type(screen.getByLabelText('Code from the app'), '000000');
    await u.click(turnOff);
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid code');
    expect(api.post).toHaveBeenCalledWith('/auth/mfa/disable', { code: '000000' });

    await u.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    await u.type(screen.getByLabelText('Recovery code'), 'AAAAA-BBBBB');
    await u.click(screen.getByRole('button', { name: 'Turn off' }));

    expect(await screen.findByRole('button', { name: 'Set up two-step sign-in' })).toBeInTheDocument();
    expect(api.post).toHaveBeenLastCalledWith('/auth/mfa/disable', { recoveryCode: 'AAAAA-BBBBB' });
  });

  test('says so when the status cannot be read', async () => {
    renderPage('fail');
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Could not read'));
    expect(screen.queryByRole('button', { name: 'Set up two-step sign-in' })).not.toBeInTheDocument();
  });

  test('the delete danger zone is absent while accountdelete is off', async () => {
    const { client } = renderPage(false, { accountdelete: false });
    await screen.findByRole('button', { name: 'Set up two-step sign-in' });
    await waitFor(() => expect(client.getQueryState(['config'])?.status).toBe('success'));
    expect(screen.queryByTestId('delete-account')).not.toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalledWith('/auth/account/deletion-preview');
  });

  test('with accountdelete on, the danger zone asks for the code when two-step is on', async () => {
    renderPage(true, { accountdelete: true });
    const zone = await screen.findByTestId('delete-account');
    await within(zone).findByRole('button', { name: 'Delete my account' });
    expect(within(zone).getByLabelText('Code from the app')).toBeInTheDocument();
  });

  // /account sits behind studio_v2; this page is in every Studio, so the forms are here too (EXC-988).
  test('the password and the address change here, with no code field while two-step is off', async () => {
    renderPage(false);
    expect(await screen.findByRole('form', { name: 'Change password' })).toBeInTheDocument();
    expect(await screen.findByRole('form', { name: 'Change email' })).toBeInTheDocument();
    expect(screen.queryByLabelText(CODE_FIELD)).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: /reset link/i })).toHaveAttribute('href', '/forgot-password');
  });

  test('with two-step on, both forms ask for a code and send it', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'pending' } } as never);
    renderPage(true);
    const email = await screen.findByRole('form', { name: 'Change email' });
    const password = screen.getByRole('form', { name: 'Change password' });
    expect(within(password).getByLabelText(CODE_FIELD)).toBeInTheDocument();
    await u.type(within(email).getByLabelText('New email address'), 'new@example.test');
    await u.type(within(email).getByLabelText('Password'), PASSWORD);
    await u.type(within(email).getByLabelText(CODE_FIELD), '123456');
    await u.click(within(email).getByRole('button', { name: /change email/i }));
    expect(api.post).toHaveBeenCalledWith('/auth/email-change', { newEmail: 'new@example.test', password: PASSWORD, code: '123456' });
  });

  test('turning two-step off takes the code field off the forms', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    renderPage(true);
    const password = await screen.findByRole('form', { name: 'Change password' });
    expect(within(password).getByLabelText(CODE_FIELD)).toBeInTheDocument();
    await u.type(screen.getByLabelText('Code from the app'), '123456');
    await u.click(screen.getByRole('button', { name: 'Turn off' }));
    await screen.findByRole('button', { name: 'Set up two-step sign-in' });
    expect(within(screen.getByRole('form', { name: 'Change password' })).queryByLabelText(CODE_FIELD)).not.toBeInTheDocument();
  });

  test('without the two-step status it offers neither form, which could not ask for the right proof', async () => {
    renderPage('fail');
    expect(await screen.findByText('Could not read your two-step sign-in status.')).toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Change password' })).not.toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Change email' })).not.toBeInTheDocument();
  });

  test('with two-step on, the recovery-code count and the session list show beside it', async () => {
    renderPage(true);
    expect(await screen.findByTestId('recovery-codes-left')).toHaveTextContent('8 recovery codes left');
    expect(await screen.findByTestId('session-aaaaaaaa-0000-4000-8000-000000000001')).toHaveTextContent('This browser');
    expect(api.get).toHaveBeenCalledWith('/auth/sessions/');
  });

  test('with two-step off there is no recovery-code section, and sessions still show', async () => {
    renderPage(false);
    expect(await screen.findByTestId('session-aaaaaaaa-0000-4000-8000-000000000001')).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'Set up two-step sign-in' })).toBeInTheDocument();
    expect(screen.queryByTestId('recovery-codes-left')).not.toBeInTheDocument();
  });
});

describe('AccountSecurityPage with studio_v2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the old address shows the Account page, whose sections are the same', async () => {
    renderPage(false, { studio_v2: true });
    expect(await screen.findByTestId('account-page')).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'Set up two-step sign-in' })).toBeInTheDocument();
    expect(screen.queryByTestId('account-security-page')).not.toBeInTheDocument();
  });
});
