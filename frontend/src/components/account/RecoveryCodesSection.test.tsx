import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { RecoveryCodesSection } from './RecoveryCodesSection';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const PASSWORD = ['Acct', '9', 'pass'].join('');

describe('RecoveryCodesSection', () => {
  beforeEach(() => vi.clearAllMocks());

  test('shows how many codes are left and warns when few remain', () => {
    const { unmount } = render(<RecoveryCodesSection left={7} />);
    expect(screen.getByTestId('recovery-codes-left')).toHaveTextContent('7 recovery codes left');
    expect(screen.getByTestId('recovery-codes-left')).not.toHaveTextContent('Regenerate');
    unmount();
    render(<RecoveryCodesSection left={1} />);
    expect(screen.getByTestId('recovery-codes-left')).toHaveTextContent('1 recovery code left');
    expect(screen.getByTestId('recovery-codes-left')).toHaveTextContent('Regenerate');
  });

  test('regenerating needs the password and an app code, then shows the new codes once', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { recoveryCodes: ['NEW11-AAAAA', 'NEW22-BBBBB'] } } as never);
    render(<RecoveryCodesSection left={3} />);
    await u.click(screen.getByRole('button', { name: 'Regenerate recovery codes' }));
    const submit = screen.getByRole('button', { name: 'Replace my recovery codes' });
    expect(submit).toBeDisabled();
    await u.type(screen.getByLabelText('Your password'), PASSWORD);
    expect(submit).toBeDisabled();
    await u.type(screen.getByLabelText('Code from the app'), ' 123456 ');
    await u.click(submit);
    expect(api.post).toHaveBeenCalledWith('/auth/mfa/recovery-codes', { password: PASSWORD, code: '123456' });
    const codes = await screen.findByTestId('recovery-codes');
    expect(codes).toHaveTextContent('NEW11-AAAAA');
    expect(codes).toHaveTextContent('old codes no longer work');
    await u.click(screen.getByRole('button', { name: 'I saved them' }));
    expect(screen.queryByTestId('recovery-codes')).not.toBeInTheDocument();
    expect(screen.getByTestId('recovery-codes-left')).toHaveTextContent('2 recovery codes left');
  });

  test('a refused regeneration says why and shows no codes', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'invalid code' } } });
    render(<RecoveryCodesSection left={3} />);
    await u.click(screen.getByRole('button', { name: 'Regenerate recovery codes' }));
    await u.type(screen.getByLabelText('Your password'), PASSWORD);
    await u.type(screen.getByLabelText('Code from the app'), '000000');
    await u.click(screen.getByRole('button', { name: 'Replace my recovery codes' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid code');
    expect(screen.queryByTestId('recovery-codes')).not.toBeInTheDocument();
  });
});
