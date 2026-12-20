import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { KeyStep } from './KeyStep';
import { SignStep } from './SignStep';

const CHALLENGE = { challenge: 'abc:def', namespace: 'ns', fingerprint: 'SHA256:x', expiresAt: '2099-01-01T00:00:00Z' };
const SIGNATURE = '-----BEGIN SSH SIGNATURE-----\nU1NI\n-----END SSH SIGNATURE-----';
const noop = vi.fn();

function sign(value: { signature: string; password: string }, byEmail = false) {
  render(<SignStep challenge={CHALLENGE} system="linux" onSystem={noop} value={{ ...value, code: '', useRecovery: false }} onChange={noop}
    byEmail={byEmail} twoStepOn busy={false} onSubmit={noop} onBack={noop} />);
  return screen.getByRole('button', { name: 'Add key' });
}

describe('the two steps of adding a key', () => {
  test('the Windows commands are PowerShell', () => {
    render(<KeyStep system="windows" onSystem={noop} value={{ publicKey: '', name: '', expiry: 'year' }} onChange={noop} busy={false} onSubmit={noop} onCancel={noop} />);
    expect(screen.getByText(/in PowerShell/)).toBeInTheDocument();
    expect(screen.getByText(/Get-Content/)).toBeInTheDocument();
  });
  test('the key is not sent without a whole signature', () => {
    expect(sign({ signature: '-----BEGIN SSH SIGNATURE-----', password: 'pw' })).toBeDisabled();
  });
  test('the key is not sent without the password', () => {
    expect(sign({ signature: SIGNATURE, password: '' })).toBeDisabled();
  });
  test('an account with no password needs none', () => {
    expect(sign({ signature: SIGNATURE, password: '' }, true)).toBeEnabled();
    expect(screen.getByLabelText('Code from the app')).toBeInTheDocument();
  });
});
