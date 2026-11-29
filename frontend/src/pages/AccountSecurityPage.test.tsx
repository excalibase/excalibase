import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { AccountSecurityPage } from './AccountSecurityPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('qrcode', () => ({ toDataURL: vi.fn().mockResolvedValue('data:image/png;base64,AAAA') }));

const PASSWORD = ['Acct', '9', 'pass'].join('');
const ENROLLMENT = { secret: 'JBSWY3DPEHPK3PXP', otpauthUri: 'otpauth://totp/Excalibase:dev?secret=JBSWY3DPEHPK3PXP' };

function renderPage(enabled: boolean | 'fail') {
  if (enabled === 'fail') vi.mocked(api.get).mockRejectedValue(new Error('down'));
  else vi.mocked(api.get).mockResolvedValue({ data: { enabled } } as never);
  return render(<MemoryRouter><AccountSecurityPage /></MemoryRouter>);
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
});
