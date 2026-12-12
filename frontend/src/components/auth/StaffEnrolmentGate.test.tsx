import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthGuard } from './AuthGuard';
import { useAuthStore } from '../../stores/auth-store';
import { useSecondStepGate } from '../../stores/second-step-gate';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('qrcode', () => ({ toDataURL: vi.fn().mockResolvedValue('data:image/png;base64,AAAA') }));

const PASSWORD = ['Acct', '9', 'pass'].join('');
const ADMIN = { id: 'u-admin', username: 'boss', email: 'boss@example.test', role: 'platform_admin' };

function renderGuarded() {
  return render(
    <MemoryRouter initialEntries={['/admin']}>
      <Routes>
        <Route element={<AuthGuard />}>
          <Route path="/admin" element={<div data-testid="admin-console">ADMIN</div>} />
        </Route>
        <Route path="/login" element={<div data-testid="login">LOGIN</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

describe('platform staff two-step gate', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().clearAuth();
    useSecondStepGate.getState().setRequired(false);
  });

  test('a staff account the server holds at enrolment sees only the set-up page', async () => {
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: true } } as never);
    renderGuarded();
    expect(await screen.findByTestId('staff-enrolment-gate')).toBeInTheDocument();
    expect(api.get).toHaveBeenCalledWith('/auth/me');
    expect(screen.queryByTestId('admin-console')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Set up two-step sign-in' })).toBeInTheDocument();
  });

  test('an enrolled staff account goes straight through', async () => {
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN } } as never);
    renderGuarded();
    expect(await screen.findByTestId('admin-console')).toBeInTheDocument();
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/auth/me'));
    expect(screen.queryByTestId('staff-enrolment-gate')).not.toBeInTheDocument();
  });

  test('a customer account is never asked who it is for this', async () => {
    useAuthStore.getState().setAuth({ ...ADMIN, role: 'user' });
    renderGuarded();
    expect(await screen.findByTestId('admin-console')).toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalled();
  });

  test('a refusal seen on any call turns the gate on', async () => {
    useAuthStore.getState().setAuth({ ...ADMIN, role: 'user' });
    renderGuarded();
    expect(await screen.findByTestId('admin-console')).toBeInTheDocument();
    useSecondStepGate.getState().setRequired(true);
    expect(await screen.findByTestId('staff-enrolment-gate')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-console')).not.toBeInTheDocument();
  });

  test('finishing set-up and saving the codes opens Studio', async () => {
    const u = userEvent.setup();
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: true } } as never);
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { secret: 'JBSWY3DPEHPK3PXP', otpauthUri: 'otpauth://totp/x?secret=JBSWY3DPEHPK3PXP' } } as never)
      .mockResolvedValueOnce({ data: { recoveryCodes: ['AAAAA-BBBBB'] } } as never);
    renderGuarded();
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Set up two-step sign-in' }));
    await u.type(await screen.findByLabelText('Code from the app'), '123456');
    await u.click(screen.getByRole('button', { name: 'Turn on' }));
    expect(await screen.findByTestId('recovery-codes')).toHaveTextContent('AAAAA-BBBBB');
    expect(screen.queryByTestId('admin-console')).not.toBeInTheDocument();
    await u.click(screen.getByRole('button', { name: 'I saved them' }));
    expect(await screen.findByTestId('admin-console')).toBeInTheDocument();
  });

  test('the held account can sign out', async () => {
    const u = userEvent.setup();
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: true } } as never);
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    renderGuarded();
    await u.click(await screen.findByRole('button', { name: 'Sign out' }));
    expect(await screen.findByTestId('login')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/logout');
  });

  test('a held tab opens once set-up finishes in another tab and this one is focused again', async () => {
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: true } } as never);
    renderGuarded();
    expect(await screen.findByTestId('staff-enrolment-gate')).toBeInTheDocument();
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: false } } as never);
    window.dispatchEvent(new Event('focus'));
    expect(await screen.findByTestId('admin-console')).toBeInTheDocument();
    expect(screen.queryByTestId('staff-enrolment-gate')).not.toBeInTheDocument();
  });

  test('a re-check never closes recovery codes this tab has not saved yet', async () => {
    const u = userEvent.setup();
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: true } } as never);
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { secret: 'JBSWY3DPEHPK3PXP', otpauthUri: 'otpauth://totp/x?secret=JBSWY3DPEHPK3PXP' } } as never)
      .mockResolvedValueOnce({ data: { recoveryCodes: ['AAAAA-BBBBB'] } } as never);
    renderGuarded();
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Set up two-step sign-in' }));
    await u.type(await screen.findByLabelText('Code from the app'), '123456');
    await u.click(screen.getByRole('button', { name: 'Turn on' }));
    expect(await screen.findByTestId('recovery-codes')).toHaveTextContent('AAAAA-BBBBB');
    vi.mocked(api.get).mockClear();
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: false } } as never);
    window.dispatchEvent(new Event('focus'));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.getByTestId('recovery-codes')).toHaveTextContent('AAAAA-BBBBB');
    expect(screen.queryByTestId('admin-console')).not.toBeInTheDocument();
  });

  test('a re-check answered while the confirm call is in flight never closes the gate before the codes show', async () => {
    const u = userEvent.setup();
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: true } } as never);
    let answerConfirm: (value: unknown) => void = () => undefined;
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { secret: 'JBSWY3DPEHPK3PXP', otpauthUri: 'otpauth://totp/x?secret=JBSWY3DPEHPK3PXP' } } as never)
      .mockImplementationOnce(() => new Promise((resolve) => { answerConfirm = resolve; }) as never);
    renderGuarded();
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Set up two-step sign-in' }));
    await u.type(await screen.findByLabelText('Code from the app'), '123456');
    await u.click(screen.getByRole('button', { name: 'Turn on' }));
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: false } } as never);
    window.dispatchEvent(new Event('focus'));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByTestId('admin-console')).not.toBeInTheDocument();
    answerConfirm({ data: { recoveryCodes: ['AAAAA-BBBBB'] } });
    expect(await screen.findByTestId('recovery-codes')).toHaveTextContent('AAAAA-BBBBB');
  });

  test('a failed confirm lets the re-check work again', async () => {
    const u = userEvent.setup();
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: true } } as never);
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { secret: 'JBSWY3DPEHPK3PXP', otpauthUri: 'otpauth://totp/x?secret=JBSWY3DPEHPK3PXP' } } as never)
      .mockRejectedValueOnce(Object.assign(new Error('bad code'), { response: { status: 400, data: { error: 'That code was not accepted' } } }) as never);
    renderGuarded();
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Set up two-step sign-in' }));
    await u.type(await screen.findByLabelText('Code from the app'), '123456');
    await u.click(screen.getByRole('button', { name: 'Turn on' }));
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: false } } as never);
    window.dispatchEvent(new Event('focus'));
    expect(await screen.findByTestId('admin-console')).toBeInTheDocument();
  });

  test('a staff page waits for the check instead of showing before the gate', async () => {
    useAuthStore.getState().setAuth(ADMIN);
    let answer: (value: unknown) => void = () => undefined;
    vi.mocked(api.get).mockReturnValue(new Promise((resolve) => { answer = resolve; }) as never);
    renderGuarded();
    expect(await screen.findByTestId('staff-check-loading')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-console')).not.toBeInTheDocument();
    answer({ data: { ...ADMIN, mfaEnrollmentRequired: true } });
    expect(await screen.findByTestId('staff-enrolment-gate')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-console')).not.toBeInTheDocument();
  });

  test('a failed check still opens the page, which the server guards', async () => {
    useAuthStore.getState().setAuth(ADMIN);
    vi.mocked(api.get).mockRejectedValue(new Error('network'));
    renderGuarded();
    expect(await screen.findByTestId('admin-console')).toBeInTheDocument();
  });

  test('a gate left over from an earlier refusal clears when the server says set-up is done', async () => {
    useAuthStore.getState().setAuth(ADMIN);
    useSecondStepGate.getState().setRequired(true);
    vi.mocked(api.get).mockResolvedValue({ data: { ...ADMIN, mfaEnrollmentRequired: false } } as never);
    renderGuarded();
    expect(await screen.findByTestId('admin-console')).toBeInTheDocument();
    expect(screen.queryByTestId('staff-enrolment-gate')).not.toBeInTheDocument();
  });
});
