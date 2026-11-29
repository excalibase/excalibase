import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SecondStepForm } from './SecondStepForm';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const user = { id: 'u1', username: 'dev', email: 'dev@x.test', role: 'user' };

describe('SecondStepForm', () => {
  beforeEach(() => vi.clearAllMocks());

  test('sends the interim token and the code, then reports the signed-in account', async () => {
    const u = userEvent.setup();
    const onSignedIn = vi.fn();
    vi.mocked(api.post).mockResolvedValue({ data: { user } } as never);
    render(<SecondStepForm mfaToken="interim" onSignedIn={onSignedIn} />);

    await u.type(screen.getByLabelText('Code'), ' 123456 ');
    await u.click(screen.getByRole('button', { name: 'Verify' }));

    await waitFor(() => expect(onSignedIn).toHaveBeenCalledWith({ user }));
    expect(api.post).toHaveBeenCalledWith('/auth/login/mfa', { mfaToken: 'interim', code: '123456' });
  });

  test('a recovery code goes in its own field and sends no code', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { user } } as never);
    render(<SecondStepForm mfaToken="interim" onSignedIn={vi.fn()} />);

    await u.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    await u.type(screen.getByLabelText('Recovery code'), 'ABCDE-FGHJK');
    await u.click(screen.getByRole('button', { name: 'Verify' }));

    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/login/mfa', { mfaToken: 'interim', recoveryCode: 'ABCDE-FGHJK' }));
  });

  test('after a provider sign-in no token is sent: the cookie carries it', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { user } } as never);
    render(<SecondStepForm mfaToken="" onSignedIn={vi.fn()} />);

    await u.type(screen.getByLabelText('Code'), '654321');
    await u.click(screen.getByRole('button', { name: 'Verify' }));

    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/auth/login/mfa', { code: '654321' }));
  });

  test('a refused code shows the server reason and allows another try', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 401, data: { error: 'invalid code' } } });
    render(<SecondStepForm mfaToken="interim" onSignedIn={vi.fn()} />);

    await u.type(screen.getByLabelText('Code'), '000000');
    await u.click(screen.getByRole('button', { name: 'Verify' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('invalid code');
    expect(screen.getByRole('button', { name: 'Verify' })).toBeEnabled();
  });

  test('an empty code is not sent', async () => {
    const u = userEvent.setup();
    render(<SecondStepForm mfaToken="interim" onSignedIn={vi.fn()} />);
    await u.click(screen.getByRole('button', { name: 'Verify' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Enter the 6-digit code');
    await u.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    await u.click(screen.getByRole('button', { name: 'Verify' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Enter a recovery code');
    expect(api.post).not.toHaveBeenCalled();
  });

  test('switching back to the app clears what was typed', async () => {
    const u = userEvent.setup();
    render(<SecondStepForm mfaToken="interim" onSignedIn={vi.fn()} />);
    await u.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    await u.type(screen.getByLabelText('Recovery code'), 'ABC');
    await u.click(screen.getByRole('button', { name: 'Use the authenticator app instead' }));
    expect(screen.getByLabelText('Code')).toHaveValue('');
  });
});
