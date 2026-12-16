import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AccountKeys } from './AccountKeys';
import { api } from '../../api/client';
import { useHeldSecret } from '../../stores/held-secret';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const KEYS_URL = '/orgs/o1/iam/service-accounts/sa1/keys/';
const SECRET = 'fake-secret-0000';
const key = { keyId: 'key-one', serviceAccountId: 'sa1', name: 'deploy', status: 'active', expiresAt: '2027-01-01T00:00:00Z', createdAt: '2026-12-01T00:00:00Z' };

const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
const cacheHoldsSecret = () => client.getMutationCache().getAll().some((m) => JSON.stringify(m.state.data ?? null).includes(SECRET));

function renderKeys() {
  client.clear();
  return render(
    <QueryClientProvider client={client}>
      <AccountKeys orgId="o1" accountId="sa1" />
    </QueryClientProvider>,
  );
}

describe('AccountKeys', () => {
  let keysAnswer: unknown[];
  beforeEach(() => {
    vi.clearAllMocks();
    keysAnswer = [key];
    vi.mocked(api.get).mockImplementation((url: string) =>
      url === KEYS_URL ? Promise.resolve({ data: { keys: keysAnswer } } as never) : Promise.reject(new Error(`unexpected GET ${url}`)));
  });

  test('lists keys by id with expiry and never a secret', async () => {
    renderKeys();
    const row = await screen.findByTestId('account-key');
    expect(row).toHaveTextContent('key-one');
    expect(row).toHaveTextContent('deploy');
    expect(row).toHaveTextContent('active');
    expect(document.body.textContent).not.toContain(SECRET);
  });

  test('a new key shows its secret once, with a warning, and it is gone after it is closed or the list reloads', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockImplementation(async () => {
      keysAnswer = [key, { ...key, keyId: 'key-two', name: 'ci' }];
      return { data: { ...key, keyId: 'key-two', name: 'ci', secret: SECRET } } as never;
    });
    renderKeys();
    await screen.findByTestId('account-key');
    await u.type(screen.getByLabelText('Key name'), 'ci');
    await u.click(screen.getByRole('button', { name: 'Create key' }));
    expect(api.post).toHaveBeenCalledWith(KEYS_URL, { name: 'ci', expiresInDays: 90 });
    const notice = await screen.findByTestId('new-service-key');
    expect(notice).toHaveTextContent(SECRET);
    expect(notice).toHaveTextContent('key-two');
    expect(notice).toHaveTextContent(/will not be shown again/i);
    expect(cacheHoldsSecret()).toBe(false);
    // The list refreshed behind it and holds no secret.
    await waitFor(() => expect(screen.getAllByTestId('account-key')).toHaveLength(2));
    expect(within(screen.getAllByTestId('account-key')[1]).queryByText(SECRET)).not.toBeInTheDocument();
    await u.click(within(notice).getByRole('button', { name: /i have saved it/i }));
    expect(screen.queryByTestId('new-service-key')).not.toBeInTheDocument();
    expect(cacheHoldsSecret()).toBe(false);
    expect(document.body.textContent).not.toContain(SECRET);
  });

  test('the copy button puts the secret on the clipboard', async () => {
    const u = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    vi.mocked(api.post).mockResolvedValue({ data: { ...key, keyId: 'key-two', secret: SECRET } } as never);
    renderKeys();
    await screen.findByTestId('account-key');
    await u.click(screen.getByRole('button', { name: 'Create key' }));
    await u.click(await screen.findByRole('button', { name: /copy secret/i }));
    expect(writeText).toHaveBeenCalledWith(SECRET);
    expect(await screen.findByText(/copied/i)).toBeInTheDocument();
  });

  test('the secret dialog is held and nothing but "I have saved it" closes it', async () => {
    const u = userEvent.setup();
    useHeldSecret.setState({ holders: [] });
    vi.mocked(api.post).mockResolvedValue({ data: { ...key, keyId: 'key-two', secret: SECRET } } as never);
    renderKeys();
    await screen.findByTestId('account-key');
    await u.click(screen.getByRole('button', { name: 'Create key' }));
    const dialog = await screen.findByRole('dialog', { name: 'Service account key created' });
    expect(within(dialog).queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toHaveLength(1);
    await u.keyboard('{Escape}');
    expect(screen.getByRole('dialog', { name: 'Service account key created' })).toBeInTheDocument();
    await u.click(within(dialog).getByRole('button', { name: /i have saved it/i }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('the secret is not stored in the browser', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { ...key, keyId: 'key-two', secret: SECRET } } as never);
    const u = userEvent.setup();
    renderKeys();
    await screen.findByTestId('account-key');
    await u.click(screen.getByRole('button', { name: 'Create key' }));
    await screen.findByTestId('new-service-key');
    expect(JSON.stringify({ ...localStorage })).not.toContain(SECRET);
    expect(JSON.stringify({ ...sessionStorage })).not.toContain(SECRET);
  });

  test('a refused key shows the server text and no secret notice', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'the account already has the most keys it may have' } } });
    renderKeys();
    await screen.findByTestId('account-key');
    await u.click(screen.getByRole('button', { name: 'Create key' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('the account already has the most keys it may have');
    expect(screen.queryByTestId('new-service-key')).not.toBeInTheDocument();
  });

  test('revoking asks first, then revokes that key', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockResolvedValue({ data: null } as never);
    renderKeys();
    const row = await screen.findByTestId('account-key');
    await u.click(within(row).getByRole('button', { name: /revoke/i }));
    await u.click(screen.getByTestId('modal-cancel'));
    expect(api.delete).not.toHaveBeenCalled();
    await u.click(within(row).getByRole('button', { name: /revoke/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${KEYS_URL}key-one`));
  });

  test('a refused revoke shows the server text, and a revoked key has no revoke button', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 403, data: { error: 'only an Owner may change this account' } } });
    keysAnswer = [key, { ...key, keyId: 'key-old', status: 'revoked' }];
    renderKeys();
    const rows = await screen.findAllByTestId('account-key');
    expect(within(rows[1]).queryByRole('button', { name: /revoke/i })).not.toBeInTheDocument();
    await u.click(within(rows[0]).getByRole('button', { name: /revoke/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent('only an Owner may change this account');
  });
});
