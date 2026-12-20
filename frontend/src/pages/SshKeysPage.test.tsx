import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { SshKeysPage } from './SshKeysPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const PUB = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLEexampleEXAMPLEexample0123456789ab';
const PRIVATE = '-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----';
const SIGNATURE = '-----BEGIN SSH SIGNATURE-----\nU1NIU0lH\n-----END SSH SIGNATURE-----';
const CHALLENGE = { challenge: 'excalibase:00ff:u1:1790000000:SHA256:abc', namespace: 'excalibase-ssh-key', fingerprint: 'SHA256:abc', expiresAt: '2099-01-01T00:00:00Z' };
const KEY = { id: 'sshk_1', name: 'laptop', algorithm: 'ssh-ed25519', fingerprint: 'SHA256:zzz', createdAt: '2026-12-01T00:00:00Z', expiresAt: '2099-01-01T00:00:00Z' };

function reads(keys: unknown[], addConfirmation = 'password') {
  vi.mocked(api.get).mockImplementation((url: string) => Promise.resolve({
    data: url.startsWith('/auth/mfa') ? { enabled: false } : { keys, addConfirmation },
  }) as never);
}

function open() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}><MemoryRouter><SshKeysPage /></MemoryRouter></QueryClientProvider>);
}

async function startAdd(u: ReturnType<typeof userEvent.setup>) {
  await u.click(await screen.findByRole('button', { name: 'Add SSH key' }));
  await u.type(screen.getByLabelText('Name for this key'), 'laptop');
}

describe('SshKeysPage', () => {
  beforeEach(() => vi.resetAllMocks());

  test('lists name, fingerprint, expiry and last use', async () => {
    reads([KEY, { ...KEY, id: 'sshk_2', name: 'old', expiresAt: '2020-01-01T00:00:00Z' }]);
    open();
    const row = (await screen.findByText('laptop')).closest('li') as HTMLElement;
    expect(row).toHaveTextContent('SHA256:zzz');
    expect(row).toHaveTextContent(/never used/i);
    expect(screen.getByText('old').closest('li')).toHaveTextContent(/expired/i);
  });

  test('a private key is removed from the box and nothing is sent', async () => {
    reads([]);
    const u = userEvent.setup();
    open();
    await startAdd(u);
    const box = screen.getByLabelText('Your public key');
    await u.click(box);
    await u.paste(PRIVATE);
    expect(box).toHaveValue('');
    expect(screen.getByRole('alert')).toHaveTextContent(/private key.*not sent/i);
    await u.click(screen.getByRole('button', { name: 'Continue' }));
    expect(api.post).not.toHaveBeenCalled();
  });

  test('adds a key: challenge, the command to sign it, then key, signature and password', async () => {
    reads([]);
    vi.mocked(api.post).mockResolvedValueOnce({ data: CHALLENGE } as never).mockResolvedValueOnce({ status: 201, data: KEY } as never);
    const u = userEvent.setup();
    open();
    await startAdd(u);
    await u.click(screen.getByLabelText('Your public key'));
    await u.paste(`${PUB} me@host`);
    await u.click(screen.getByRole('button', { name: 'Continue' }));
    expect(api.post).toHaveBeenLastCalledWith('/auth/ssh-keys/challenge', { publicKey: PUB });
    expect(await screen.findByTestId('sign-command')).toHaveTextContent(`printf '%s' '${CHALLENGE.challenge}'`);
    await u.click(screen.getByRole('button', { name: 'Windows' }));
    expect(screen.getByTestId('sign-command')).toHaveTextContent('Set-Content -NoNewline');
    expect(screen.getByText(/5 times an hour/)).toBeInTheDocument();
    await u.click(screen.getByLabelText('The signature it printed'));
    await u.paste(SIGNATURE);
    await u.type(screen.getByLabelText('Your password'), 'pw-1');
    await u.click(screen.getByRole('button', { name: 'Add key' }));
    await waitFor(() => expect(api.post).toHaveBeenLastCalledWith('/auth/ssh-keys/', {
      publicKey: PUB, name: 'laptop', challenge: CHALLENGE.challenge, signature: SIGNATURE, password: 'pw-1', code: '',
    }));
    expect(await screen.findByRole('status')).toHaveTextContent(/key added/i);
  });

  test('a wrong password keeps the same text to sign; a refused key starts again', async () => {
    reads([]);
    vi.mocked(api.post).mockResolvedValueOnce({ data: CHALLENGE } as never)
      .mockRejectedValueOnce({ response: { status: 403, data: { error: 'incorrect password' } } })
      .mockRejectedValueOnce({ response: { status: 400, data: { error: 'cannot add this key' } } });
    const u = userEvent.setup();
    open();
    await startAdd(u);
    await u.click(screen.getByLabelText('Your public key'));
    await u.paste(PUB);
    await u.click(screen.getByRole('button', { name: 'Continue' }));
    await u.click(await screen.findByLabelText('The signature it printed'));
    await u.paste(SIGNATURE);
    await u.type(screen.getByLabelText('Your password'), 'bad');
    await u.click(screen.getByRole('button', { name: 'Add key' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('incorrect password');
    expect(screen.getByTestId('sign-command')).toBeInTheDocument();
    await u.click(screen.getByRole('button', { name: 'Add key' }));
    await waitFor(() => expect(screen.queryByTestId('sign-command')).not.toBeInTheDocument());
    expect(screen.getByRole('alert')).toHaveTextContent('cannot add this key');
    expect(screen.getByLabelText('Your public key')).toHaveValue(PUB);
  });

  test('an account with no password is told to check its mail', async () => {
    reads([], 'email');
    vi.mocked(api.post).mockResolvedValueOnce({ data: CHALLENGE } as never)
      .mockResolvedValueOnce({ status: 202, data: { status: 'confirm_by_email', expiresInMinutes: 30 } } as never);
    const u = userEvent.setup();
    open();
    await startAdd(u);
    await u.click(screen.getByLabelText('Your public key'));
    await u.paste(PUB);
    await u.click(screen.getByRole('button', { name: 'Continue' }));
    await u.click(await screen.findByLabelText('The signature it printed'));
    await u.paste(SIGNATURE);
    expect(screen.queryByLabelText('Your password')).not.toBeInTheDocument();
    await u.click(screen.getByRole('button', { name: 'Add key' }));
    expect(await screen.findByRole('status')).toHaveTextContent(/check your mail.*30 minutes/i);
  });

  test('removes a key after asking', async () => {
    reads([KEY]);
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 204 } as never);
    const u = userEvent.setup();
    open();
    await u.click(await screen.findByRole('button', { name: 'Remove laptop' }));
    expect(api.delete).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toHaveTextContent(/closed within about 30 seconds/);
    await u.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Remove key' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/auth/ssh-keys/sshk_1'));
  });
});
