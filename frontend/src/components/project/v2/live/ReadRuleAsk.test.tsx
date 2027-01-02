import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { plane, renderTab, resetPlane, settle } from '../../../services/v2/dbTabTestKit';
import { ReadRule } from './ReadRule';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const RULES = '/provision/p1/permissions/';
const READERS = '/provision/p1/documentdb/collections/orders/readers/';
const full = (role: string) => ({ table: 'app.orders', role, select: { filter: {}, columns: '*' } });
const custom = { table: 'app.orders', role: 'user', select: { filter: { owner: { _eq: 'X-Excalibase-User-Id' } }, columns: '*' } };
const rules = (...tables: unknown[]) => { plane.routes[RULES] = { projectId: 'p1', version: 1, functions: [], functionPermissions: [], tables }; };
const pick = async (value: string) => userEvent.selectOptions(await screen.findByRole('combobox'), value);
const show = () => renderTab(<ReadRule projectId="p1" table="app.orders" name="orders" />);
const press = async (name: string) => userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name }));
// Every read from now on waits until the returned function is called.
const hold = () => {
  let free = () => {};
  const gate = new Promise<void>((resolve) => { free = resolve; });
  const real = vi.mocked(api.get).getMockImplementation()!;
  vi.mocked(api.get).mockImplementation((async (url: string) => { await gate; return real(url); }) as never);
  return () => free();
};

beforeEach(() => { resetPlane(); vi.mocked(api.put).mockResolvedValue({ data: {} } as never); });

describe('a collection is not opened to signed-in users without a word (EXC-1620)', () => {
  test('the words come before anything is sent', async () => {
    rules(); show();
    await pick('users');
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent('Let every signed-in user read orders?');
    expect(dialog).toHaveTextContent('every document in orders, not only their own');
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus();
    await press('Allow signed-in users');
    await waitFor(() => expect(vi.mocked(api.put).mock.calls).toEqual([[READERS, { readers: 'users' }]]));
  });
  test('cancel sends nothing and the list still says nobody', async () => {
    rules(); show();
    await pick('users');
    await press('Cancel');
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('combobox')).toHaveValue('nobody');
  });
  test('from public to signed-in users is a step back: no question, sent once', async () => {
    rules(full('anon'), full('user')); show();
    await pick('users');
    await waitFor(() => expect(vi.mocked(api.put).mock.calls).toEqual([[READERS, { readers: 'users' }]]));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
  test('closing asks nothing', async () => {
    rules(full('user')); show();
    await pick('nobody');
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(READERS, { readers: 'nobody' }));
  });
  test.each([['users', 'Allow signed-in users'], ['public', 'Make public']])('rules written by hand while the question for %s is open are not replaced', async (choice, button) => {
    rules(); show();
    await pick(choice);
    await screen.findByRole('dialog');
    rules(custom);
    await press(button);
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('alert')).toHaveTextContent('somebody else changed who can read orders in the meantime');
    expect(screen.getByRole('combobox')).toHaveValue('custom');
  });
  test('also when the page has already read the other rules before the click', async () => {
    rules(); show();
    await pick('users');
    await screen.findByRole('dialog');
    rules(custom);
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 5_300)); });
    expect(screen.getByRole('combobox')).toHaveValue('custom');
    await press('Allow signed-in users');
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('alert')).toHaveTextContent('somebody else changed');
  }, 15_000);
  test('rules that cannot be read at the confirm: nothing is sent', async () => {
    rules(); show();
    await pick('users');
    await screen.findByRole('dialog');
    plane.failing.add(RULES);
    await press('Allow signed-in users');
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('alert')).toHaveTextContent('The server said no');
    plane.failing.clear();
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 5_300)); });
    expect(screen.getByRole('combobox')).toHaveValue('nobody');
    expect(screen.getByRole('alert')).toHaveTextContent('Not changed. The server said no');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  }, 15_000);
  test('cancel while that read hangs: nothing is sent when it answers', async () => {
    rules(); show();
    await pick('users');
    await screen.findByRole('dialog');
    const free = hold();
    await press('Allow signed-in users');
    await press('Cancel');
    free();
    await settle();
    expect(api.put).not.toHaveBeenCalled();
  });
  test('a double click sends once', async () => {
    rules(); show();
    await pick('users');
    await userEvent.dblClick(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Allow signed-in users' }));
    await settle();
    expect(api.put).toHaveBeenCalledTimes(1);
  });
  test('a refused save says who can still read', async () => {
    rules(); show();
    vi.mocked(api.put).mockRejectedValue(Object.assign(new Error('x'), { response: { status: 409, data: { error: 'the project is paused' } } }));
    await pick('users');
    await press('Allow signed-in users');
    expect(await screen.findByRole('alert')).toHaveTextContent('Not changed, who can read is still: Nobody (secret keys only)');
  });
});

// The list may be old: the page reads the rules every few seconds only.
describe('a step back from public is not sent on an old page (EXC-1620)', () => {
  const open = async () => { rules(full('anon'), full('user')); show(); return screen.findByRole('combobox'); };

  test.each([['closed', []], ['limited to own documents', [custom]]])('%s by another person meanwhile: stays so, and the page says why', async (_, now) => {
    await open();
    rules(...now);
    await pick('users');
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('alert')).toHaveTextContent('somebody else changed who can read orders in the meantime');
    expect(screen.getByRole('combobox')).toHaveValue(now.length ? 'custom' : 'nobody');
  });
  test('the rules cannot be read: nothing is sent', async () => {
    await open();
    plane.failing.add(RULES);
    await pick('users');
    expect(await screen.findByText('The server said no')).toBeInTheDocument();
    expect(api.put).not.toHaveBeenCalled();
  });
  test('"Nobody" wins over a read that still runs', async () => {
    await open();
    const free = hold();
    await pick('users');
    await pick('nobody');
    free();
    await settle();
    expect(vi.mocked(api.put).mock.calls).toEqual([[READERS, { readers: 'nobody' }]]);
  });
});
