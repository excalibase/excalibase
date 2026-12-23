import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AccessKeysV2 } from './AccessKeysV2';
import { api } from '../../../api/client';
import { useHeldSecret } from '../../../stores/held-secret';
import { toast } from '../../../utils/toast';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const SECRET = 'S3cretValue_abcdefghijklmnopqrstuvwxyz0123456';
const FUTURE = '2099-01-01T00:00:00Z';
const TOKENS = '/auth/tokens';

const listed = [
  { id: 'EXCKAAAA1111BBBB', accessKeyId: 'EXCKAAAA1111BBBB', tokenPrefix: 'EXCKAAAA1111BBBB', name: 'ci deploy', scopes: 'read', projectId: 'proj-1', createdAt: '2026-09-27T01:00:00Z', expiresAt: FUTURE, lastUsed: '2026-10-01T08:00:00Z', policyId: 'pol-1' },
  { id: 'EXCKCCCC2222DDDD', accessKeyId: 'EXCKCCCC2222DDDD', tokenPrefix: 'EXCKCCCC2222DDDD', name: 'old laptop', scopes: 'read,write', createdAt: '2026-09-01T01:00:00Z', expiresAt: '2020-01-01T00:00:00Z' },
  { id: 'hash-legacy', tokenPrefix: 'excb_9f8e7d6', name: 'legacy script', scopes: '', createdAt: '2026-08-01T01:00:00Z' },
];
const created = { token: `EXCKNEW0001.${SECRET}`, accessKeyId: 'EXCKNEW0001', secretAccessKey: SECRET, prefix: 'EXCKNEW0001', name: 'storefront seed', scopes: 'read', expiresAt: FUTURE };

interface Setup { tokens?: unknown; tokensFail?: boolean }

function setup({ tokens = listed, tokensFail = false }: Setup = {}) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: { accesskeys: true } } } as never;
    if (url === TOKENS) {
      if (tokensFail) throw { response: { status: 500, data: { error: 'database is down' } } };
      return { data: tokens } as never;
    }
    if (url === '/provision') return { data: [{ projectId: 'proj-1', projectName: 'storefront', orgId: 'org-mine' }] } as never;
    if (url === '/orgs') return { data: [{ id: 'org-mine', name: 'Mine', slug: 'mine', tier: 'FREE', ownerId: 'u' }] } as never;
    throw new Error(`unexpected GET ${url}`);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><MemoryRouter><AccessKeysV2 /></MemoryRouter></QueryClientProvider>);
}

// The table is on screen once its first key has loaded; assertions about absence come after this.
const loaded = () => screen.findByText('EXCKAAAA1111BBBB');

async function createKey() {
  vi.mocked(api.post).mockResolvedValue({ data: created } as never);
  await loaded();
  await userEvent.click(screen.getByRole('button', { name: 'Create access key' }));
  await userEvent.type(screen.getByLabelText('Key name'), 'storefront seed');
  await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
  return screen.findByText('Access key created');
}

beforeEach(() => {
  vi.mocked(api.post).mockReset();
  vi.mocked(api.delete).mockReset();
  useHeldSecret.setState({ holders: [] });
});
afterEach(() => vi.restoreAllMocks());

describe('the access keys table', () => {
  test('lists each key with the columns of the board and counts the active ones', async () => {
    setup();
    await loaded();
    const headers = screen.getAllByRole('columnheader').map((h) => h.textContent);
    expect(headers).toEqual(['Access key ID', 'Owner', 'Status', 'Created', 'Last used', 'Expires', 'Actions']);
    const row = screen.getByTestId('access-key-EXCKAAAA1111BBBB');
    expect(within(row).getByText('ci deploy')).toBeInTheDocument();
    expect(within(row).getByText(/Read only · storefront/)).toBeInTheDocument();
    expect(within(row).getByTestId('key-status')).toHaveTextContent('Active');
    expect(within(row).getByTestId('key-policy')).toHaveTextContent('pol-1');
    expect(screen.getByTestId('access-key-EXCKCCCC2222DDDD')).toHaveTextContent('Expired');
    expect(screen.getByText(/Legacy token/)).toBeInTheDocument();
    expect(screen.getByText(/You hold 1 of 2 active access keys/)).toBeInTheDocument();
  });

  test('an expired key can only be deleted, and the cleanup note names it', async () => {
    setup();
    await loaded();
    const expired = screen.getByTestId('access-key-EXCKCCCC2222DDDD');
    expect(within(expired).queryByRole('button', { name: /Rotate/ })).not.toBeInTheDocument();
    expect(within(expired).getByRole('button', { name: /Delete old laptop/ })).toBeInTheDocument();
    expect(screen.getByRole('region', { name: 'Cleanup' })).toHaveTextContent('1 expired key can be deleted');
    expect(screen.getByRole('region', { name: 'Cleanup' })).toHaveTextContent('old laptop');
  });

  test('says so when there are no keys, and offers the way to make one', async () => {
    setup({ tokens: [] });
    expect(await screen.findByText('No access keys yet')).toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: 'Create access key' }).length).toBeGreaterThan(0);
    expect(screen.queryByRole('region', { name: 'Cleanup' })).not.toBeInTheDocument();
  });

  test('a failed load says what happened and retries', async () => {
    setup({ tokensFail: true });
    expect(await screen.findByText('Could not load your access keys')).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('database is down');
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  });

  test('delete asks first, then removes the key; a refusal stays on screen', async () => {
    setup();
    await loaded();
    await userEvent.click(screen.getByRole('button', { name: /Delete old laptop/ }));
    expect(api.delete).not.toHaveBeenCalled();
    vi.mocked(api.delete).mockRejectedValueOnce({ response: { status: 409, data: { error: 'the key is in use' } } });
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByText('the key is in use')).toBeInTheDocument();
    expect(api.delete).toHaveBeenCalledWith(`${TOKENS}/EXCKCCCC2222DDDD`);
  });
});

describe('ending a key early', () => {
  const EXPIRE = `${TOKENS}/EXCKAAAA1111BBBB/expire`;

  test('Expire now asks first, then ends the key one second from now, and the table is read again', async () => {
    const success = vi.spyOn(toast, 'success').mockReturnValue(1);
    setup();
    await loaded();
    const row = screen.getByTestId('access-key-EXCKAAAA1111BBBB');
    vi.mocked(api.post).mockResolvedValue({ data: { expiresAt: '2026-12-19T10:00:01Z', changed: true } } as never);
    await userEvent.click(within(row).getByRole('button', { name: /Expire ci deploy/ }));
    expect(api.post).not.toHaveBeenCalled();
    const dialog = screen.getByRole('dialog', { name: 'Expire access key' });
    expect(within(dialog).getByRole('radio', { name: 'Expire now' })).toBeChecked();
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(EXPIRE, { expiresInSeconds: 1 }));
    await waitFor(() => expect(success).toHaveBeenCalledWith('Access key expired'));
    const reads = vi.mocked(api.get).mock.calls.filter(([url]) => url === TOKENS).length;
    expect(reads).toBeGreaterThan(1);
  });

  test('a later end than the key has is not offered; an earlier one is sent as seconds from now', async () => {
    const endsIn2Days = new Date(Date.now() + 2 * 24 * 3600 * 1000).toISOString();
    setup({ tokens: [{ ...listed[0], expiresAt: endsIn2Days }] });
    await loaded();
    vi.mocked(api.post).mockResolvedValue({ data: { expiresAt: endsIn2Days, changed: true } } as never);
    await userEvent.click(screen.getByRole('button', { name: /Expire ci deploy/ }));
    expect(screen.getByRole('radio', { name: 'In 7 days' })).toBeDisabled();
    expect(screen.getByRole('radio', { name: 'In 24 hours' })).toBeEnabled();
    await userEvent.click(screen.getByRole('radio', { name: 'In 24 hours' }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(EXPIRE, { expiresInSeconds: 86400 }));
  });

  test('a refusal stays on screen and the key is not shown as ended', async () => {
    const success = vi.spyOn(toast, 'success').mockReturnValue(1);
    setup();
    await loaded();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 409, data: { error: 'this token has already expired' } } });
    await userEvent.click(screen.getByRole('button', { name: /Expire ci deploy/ }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByText('this token has already expired')).toBeInTheDocument();
    expect(success).not.toHaveBeenCalled();
  });

  test('the server saying nothing changed is told to the person, not shown as success', async () => {
    const success = vi.spyOn(toast, 'success').mockReturnValue(1);
    setup();
    await loaded();
    vi.mocked(api.post).mockResolvedValue({ data: { expiresAt: FUTURE, changed: false } } as never);
    await userEvent.click(screen.getByRole('button', { name: /Expire ci deploy/ }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByText(/already ends sooner/)).toBeInTheDocument();
    expect(success).not.toHaveBeenCalled();
  });

  // Control: an expired key and a legacy token have nothing to end early.
  test('an expired key and a legacy token have no Expire button', async () => {
    setup();
    await loaded();
    expect(within(screen.getByTestId('access-key-EXCKCCCC2222DDDD')).queryByRole('button', { name: /Expire/ })).not.toBeInTheDocument();
    expect(within(screen.getByTestId('access-key-hash-legacy')).queryByRole('button', { name: /Expire/ })).not.toBeInTheDocument();
  });
});

describe('creating a key', () => {
  test('sends the form as before and shows the secret once in a dialog that nothing dismisses', async () => {
    setup();
    await createKey();
    expect(api.post).toHaveBeenCalledWith(TOKENS, expect.objectContaining({ name: 'storefront seed', scopes: ['read'], expiresIn: '90d' }));
    const dialog = screen.getByRole('dialog', { name: 'Access key created' });
    expect(within(dialog).getByLabelText('Key id')).toHaveValue('EXCKNEW0001');
    const secret = within(dialog).getByLabelText('Secret');
    expect(secret).toHaveAttribute('type', 'password');
    expect(secret).toHaveValue(SECRET);
    expect(within(dialog).queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
    await userEvent.keyboard('{Escape}');
    expect(screen.getByRole('dialog', { name: 'Access key created' })).toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toHaveLength(1);
  });

  test('Show reveals the secret and Copy puts it on the clipboard', async () => {
    const write = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: write }, configurable: true });
    setup();
    await createKey();
    await userEvent.click(screen.getByRole('button', { name: 'Show secret' }));
    expect(screen.getByLabelText('Secret')).toHaveAttribute('type', 'text');
    await userEvent.click(screen.getByRole('button', { name: 'Copy secret' }));
    expect(write).toHaveBeenCalledWith(SECRET);
    expect(await screen.findByText('Secret copied to the clipboard.')).toBeInTheDocument();
  });

  test('"I have saved it" is the way out and lets go of the hold', async () => {
    setup();
    await createKey();
    await userEvent.click(screen.getByRole('button', { name: 'I have saved it' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.queryByDisplayValue(SECRET)).not.toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('the form closes on Escape and without a hold, since no secret exists yet', async () => {
    setup();
    await loaded();
    await userEvent.click(screen.getByRole('button', { name: 'Create access key' }));
    expect(screen.getByRole('dialog', { name: 'Create access key' })).toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toEqual([]);
    await userEvent.keyboard('{Escape}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('while the request is in flight nothing dismisses the dialog, and the secret still appears', async () => {
    setup();
    await loaded();
    let answer: (value: unknown) => void = () => {};
    vi.mocked(api.post).mockReturnValue(new Promise((resolve) => { answer = resolve; }) as never);
    await userEvent.click(screen.getByRole('button', { name: 'Create access key' }));
    await userEvent.type(screen.getByLabelText('Key name'), 'storefront seed');
    await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    const dialog = screen.getByRole('dialog', { name: 'Create access key' });
    expect(within(dialog).queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeDisabled();
    await userEvent.keyboard('{Escape}');
    expect(screen.getByRole('dialog', { name: 'Create access key' })).toBeInTheDocument();
    answer({ data: created });
    expect(await screen.findByText('Access key created')).toBeInTheDocument();
    expect(screen.getByLabelText('Secret')).toHaveValue(SECRET);
  });

  test('a refused create frees the dialog again', async () => {
    setup();
    await loaded();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'too many keys' } } });
    await userEvent.click(screen.getByRole('button', { name: 'Create access key' }));
    await userEvent.type(screen.getByLabelText('Key name'), 'x');
    await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
    await screen.findByRole('alert');
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeEnabled();
    await userEvent.keyboard('{Escape}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('a name is required and the server refusal is shown in the form', async () => {
    setup();
    await loaded();
    await userEvent.click(screen.getByRole('button', { name: 'Create access key' }));
    await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
    expect(await screen.findByText('Give the key a name so you can recognise it later.')).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 409, data: { error: 'You already hold 2 active keys' } } });
    await userEvent.type(screen.getByLabelText('Key name'), 'third');
    await userEvent.click(screen.getByRole('button', { name: 'Create key' }));
    expect(await screen.findByText('You already hold 2 active keys')).toBeInTheDocument();
    expect(screen.getByRole('dialog', { name: 'Create access key' })).toBeInTheDocument();
  });
});

describe('rotating a key', () => {
  test('sends the chosen grace and shows the new secret in the same locked dialog', async () => {
    setup();
    await loaded();
    vi.mocked(api.post).mockResolvedValue({ data: { ...created, name: 'ci deploy' } } as never);
    await userEvent.click(screen.getByRole('button', { name: /Rotate ci deploy/ }));
    await userEvent.click(screen.getByLabelText('Keep the old key for 15 minutes'));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${TOKENS}/EXCKAAAA1111BBBB/rotate`, { graceSeconds: 900 }));
    expect(await screen.findByRole('dialog', { name: 'Access key created' })).toBeInTheDocument();
    await userEvent.keyboard('{Escape}');
    expect(screen.getByRole('dialog', { name: 'Access key created' })).toBeInTheDocument();
  });
});

describe('the access keys table on a phone', () => {
  test('a key is a stacked block with its actions on screen, each date named', async () => {
    setup();
    await loaded();
    const row = screen.getByTestId('access-key-EXCKAAAA1111BBBB');
    expect(row).toHaveClass('max-md:flex', 'max-md:flex-col');
    const table = row.closest('table')!;
    expect(table).toHaveClass('max-md:block', 'max-md:min-w-0');
    expect(table.querySelector('thead')).toHaveClass('max-md:hidden');
    expect(within(row).getByRole('button', { name: /Rotate ci deploy/ }).parentElement).toHaveClass('max-md:flex-wrap');
    expect(within(row).getByTestId('key-created').className).toContain("max-md:before:content-['Created:_']");
    expect(within(row).getByTestId('key-last-used').className).toContain("max-md:before:content-['Last_used:_']");
    expect(within(row).getByTestId('key-expires').className).toContain("max-md:before:content-['Expires:_']");
  });
});
