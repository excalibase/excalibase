import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SdkKeysV2 } from './SdkKeysV2';
import { api } from '../../../api/client';
import { useHeldSecret } from '../../../stores/held-secret';
import { plane, renderTab, resetPlane, settle } from '../../services/v2/dbTabTestKit';

vi.mock('../../../hooks/useProjectRole', async (original) => (await import('../../../test/projectRole')).asOwner(original));

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const KEYS = '/projects/p1/sdk-keys/';
const PLAIN = 'esk_pub_live_PLAINTEXTSECRETVALUE0123456789';
const listed = [
  { id: 7, keyPrefix: 'abc12345', keyType: 'publishable', name: 'web app', createdAt: '2026-09-27T01:00:00Z' },
  { id: 8, keyPrefix: 'zzz99999', keyType: 'secret', name: '', createdAt: '2026-09-28T01:00:00Z' },
];

beforeEach(() => {
  resetPlane();
  useHeldSecret.setState({ holders: [] });
  plane.routes[KEYS] = { keys: listed };
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
});

const open = async () => {
  renderTab(<SdkKeysV2 />, '/project/p1');
  await screen.findByText('web app');
};

describe('API keys page', () => {
  test('one h1, the keys with type, prefix and created date, and the three-step guide', async () => {
    await open();
    expect(screen.getByRole('heading', { level: 1, name: 'API keys' })).toBeInTheDocument();
    const row = screen.getByTestId('sdk-key-7');
    expect(within(row).getByText('publishable')).toBeInTheDocument();
    expect(within(row).getByText('esk_pub_live_abc12345…')).toBeInTheDocument();
    expect(screen.getByTestId('sdk-key-8')).toHaveTextContent('—');
    expect(screen.getByText('Create a publishable key')).toBeInTheDocument();
    expect(screen.getByTestId('sdk-keys-usage')).toBeInTheDocument();
  });

  test('says when there are no keys, once the list has loaded', async () => {
    plane.routes[KEYS] = { keys: [] };
    renderTab(<SdkKeysV2 />, '/project/p1');
    expect(await screen.findByText('No keys yet.')).toBeInTheDocument();
  });

  test('a failed list says why and can be retried', async () => {
    plane.failing.add(KEYS);
    renderTab(<SdkKeysV2 />, '/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    plane.failing.delete(KEYS);
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByText('web app')).toBeInTheDocument();
  });

  test('generating a key sends name and type, shows the key once and holds the shell until it is saved', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { ...listed[0], id: 9, plaintext: PLAIN } } as never);
    await open();
    await userEvent.type(screen.getByLabelText('Key name'), ' ci ');
    await userEvent.click(screen.getByRole('button', { name: 'Generate key' }));
    expect(api.post).toHaveBeenCalledWith(KEYS, { name: 'ci', keyType: 'publishable' });
    const notice = await screen.findByTestId('new-sdk-key');
    expect(within(notice).getByLabelText('New key')).toHaveValue(PLAIN);
    expect(useHeldSecret.getState().holders).toContain('sdk-key-secret');
    await userEvent.keyboard('{Escape}');
    expect(screen.getByTestId('new-sdk-key')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'I have saved it' }));
    expect(screen.queryByTestId('new-sdk-key')).not.toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('holds the shell while the create request is in flight', async () => {
    let finish: (v: unknown) => void = () => undefined;
    vi.mocked(api.post).mockReturnValue(new Promise((resolve) => { finish = resolve; }) as never);
    await open();
    await userEvent.click(screen.getByRole('button', { name: 'Generate key' }));
    await waitFor(() => expect(useHeldSecret.getState().holders).toContain('sdk-key-secret'));
    expect(screen.getByRole('button', { name: 'Generate key' })).toBeDisabled();
    finish({ data: { ...listed[0], id: 9, plaintext: PLAIN } });
    await screen.findByTestId('new-sdk-key');
  });

  test('a secret key carries the server-only warning', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { ...listed[1], id: 9, plaintext: 'esk_sec_live_X' } } as never);
    await open();
    await userEvent.selectOptions(screen.getByLabelText('Key type'), 'secret');
    await userEvent.click(screen.getByRole('button', { name: 'Generate key' }));
    expect(await screen.findByText(/Server only/)).toBeInTheDocument();
  });

  test('a refused create says why and holds nothing', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'Key limit reached' } } });
    await open();
    await userEvent.click(screen.getByRole('button', { name: 'Generate key' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Key limit reached');
    await settle();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('revoking asks in a dialog, not the browser, and deletes that key', async () => {
    const confirm = vi.spyOn(window, 'confirm');
    await open();
    await userEvent.click(within(screen.getByTestId('sdk-key-7')).getByRole('button', { name: 'Revoke' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('web app');
    await userEvent.click(within(dialog).getByRole('button', { name: /Revoke/ }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${KEYS}7`));
    expect(confirm).not.toHaveBeenCalled();
  });

  // EXC-1221: a token already handed out is not looked up again, so revoking ends sign-ins, not sessions.
  test('the revoke dialog says what revoking does and what it leaves working', async () => {
    await open();
    await userEvent.click(within(screen.getByTestId('sdk-key-7')).getByRole('button', { name: 'Revoke' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('No new sign-ins with this key from now on. Tokens made with it stop working within seconds. Users who are already signed in stay signed in. What anon may read or write in your tables stays open to anyone, with or without a key.');
    expect(dialog).not.toHaveTextContent('immediately');
  });

  // A secret-key session may itself create keys, so revoking the leaked one may not be enough.
  test('revoking a secret key says to look for keys you do not know', async () => {
    vi.mocked(api.get).mockImplementation(async (url: string) => (url === KEYS
      ? { data: { keys: [{ id: 9, keyType: 'secret', keyPrefix: 'wxyz', name: 'server', createdAt: '2026-12-01T00:00:00Z' }] } }
      : { data: {} }) as never);
    renderTab(<SdkKeysV2 />, '/project/p1');
    await userEvent.click(within(await screen.findByTestId('sdk-key-9')).getByRole('button', { name: 'Revoke' }));
    expect(await screen.findByRole('dialog')).toHaveTextContent('If this key leaked, also check the list for keys you do not know, and check your users\' roles.');
  });

  test('revoking a publishable key does not say that', async () => {
    await open();
    await userEvent.click(within(screen.getByTestId('sdk-key-7')).getByRole('button', { name: 'Revoke' }));
    expect(await screen.findByRole('dialog')).not.toHaveTextContent('keys you do not know');
  });

  test('a refused revoke says why', async () => {
    vi.mocked(api.delete).mockRejectedValue({ response: { data: { error: 'Not allowed' } } });
    await open();
    await userEvent.click(within(screen.getByTestId('sdk-key-7')).getByRole('button', { name: 'Revoke' }));
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: /Revoke/ }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Not allowed');
  });
});
