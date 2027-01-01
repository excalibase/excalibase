import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import type { PermissionDocument } from '../../../../api/permissions';
import { ApiAccessView } from './ApiAccessView';
import { plane, renderTab, resetPlane, settle } from '../dbTabTestKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

// EXC-1616: a right given back by a tick covers all rows; Studio says so before it saves.

const OWN = { customer_id: { _eq: 'X-Excalibase-User-Id' } };
const DOCUMENT = '/provision/p1/permissions/';
const EMPTY: PermissionDocument = { projectId: 'p1', version: 1, tables: [], functions: [], functionPermissions: [] };
type Rules = Record<string, unknown>;

// The fake server keeps what was saved and removed, so a second save meets what the first left behind.
function serve(user: Rules) {
  plane.routes[DOCUMENT] = { ...EMPTY, tables: [{ table: 'public.orders', role: 'user', ...user }] };
  plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1' };
  plane.routes['/schema/p1/tables/orders/columns'] = [{ name: 'customer_id', dataType: 'uuid', nullable: false, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 1 }];
  const change = (url: string, rule: unknown) => {
    const [table, role, operation] = /tables\/(.+)\/roles\/(.+)\/(.+)$/.exec(url)!.slice(1);
    const now = plane.routes[DOCUMENT] as { tables: Rules[] };
    const others = now.tables.filter((entry) => entry.table !== table || entry.role !== role);
    const entry = { ...(now.tables.find((e) => e.table === table && e.role === role) ?? { table, role }), [operation]: rule };
    plane.routes[DOCUMENT] = { ...now, tables: [...others, entry] };
    return Promise.resolve({ data: rule } as never);
  };
  vi.mocked(api.put).mockImplementation((url: string, rule: unknown) => change(url, rule));
  vi.mocked(api.delete).mockImplementation((url: string) => change(url, undefined));
}

const view = (...names: string[]) => renderTab(<ApiAccessView projectId="p1" tables={['orders', ...names].map((name) => ({ name, schema: 'public' }))} />);
const box = (word: string) => screen.findByRole('checkbox', { name: `orders user ${word}` });
const pressSave = () => userEvent.click(screen.getByRole('button', { name: 'Save rules' }));
const tick = async (word: string) => { await userEvent.click(await box(word)); await pressSave(); };
async function takeAway(word: string) {
  await tick(word);
  await waitFor(() => expect(screen.getByRole('button', { name: 'Save rules' })).toBeDisabled());
  expect(api.delete).toHaveBeenCalledTimes(1);
}

beforeEach(resetPlane);

describe('a tick that opens all rows (EXC-1616)', () => {
  test('a right taken away and given back does not open all rows without a word', async () => {
    serve({ select: { filter: OWN, columns: ['customer_id'] } });
    view();
    await takeAway('read');
    await tick('read');
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent('orders');
    expect(dialog).toHaveTextContent('user');
    expect(dialog).toHaveTextContent('Read');
    expect(dialog).toHaveTextContent(/all rows and all columns/i);
  });

  test('also when the page was loaded anew between the two saves', async () => {
    serve({ select: { filter: OWN, columns: '*' } });
    const first = view();
    await takeAway('read');
    first.unmount();
    view();
    await tick('read');
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toHaveTextContent(/all rows/i);
  });

  test.each([['insert', 'Insert', /any new row/i], ['update', 'Update', /all rows/i], ['delete', 'Delete', /all rows/i]])('a given back %s is asked about too', async (word, label, says) => {
    serve({ [word]: { filter: OWN, check: OWN, columns: ['customer_id'], set: { customer_id: 'X-Excalibase-User-Id' } } });
    view();
    await takeAway(word);
    await tick(word);
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toHaveTextContent(label);
    expect(screen.getByRole('dialog')).toHaveTextContent(says);
    expect(screen.getByRole('dialog')).toHaveTextContent('without a row filter, a column limit or presets');
  });

  test('who wants all rows readable says so once and it is saved', async () => {
    serve({});
    view();
    await tick('read');
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Allow all rows' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1));
    expect(vi.mocked(api.put).mock.calls[0][1]).toEqual({ filter: {}, columns: '*' });
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  test('a double click saves once', async () => {
    serve({});
    view();
    await tick('read');
    await userEvent.dblClick(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Allow all rows' }));
    await settle();
    expect(api.put).toHaveBeenCalledTimes(1);
  });

  test('cancel saves nothing and keeps the tick', async () => {
    serve({});
    view();
    await tick('read');
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    expect(api.put).not.toHaveBeenCalled();
    expect(await box('read')).toBeChecked();
  });

  test('the rows can be limited instead, before anything is saved', async () => {
    serve({});
    view();
    await tick('read');
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Limit rows for user read on orders' }));
    const panel = await screen.findByTestId('sidepanel');
    expect(within(panel).getByRole('button', { name: 'Save permission' })).toBeDisabled();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('taking rights away asks nothing', async () => {
    serve({ select: { filter: OWN, columns: '*' } });
    view();
    await takeAway('read');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('a filter another person saved meanwhile is not written over', async () => {
    serve({});
    view();
    await userEvent.click(await box('read'));
    plane.routes[DOCUMENT] = { ...EMPTY, tables: [{ table: 'public.orders', role: 'user', select: { filter: OWN, columns: '*' } }] };
    await pressSave();
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.getByText(JSON.stringify(OWN))).toBeInTheDocument();
  });

  test('rules that cannot be read again are not saved blindly', async () => {
    serve({});
    view();
    await userEvent.click(await box('read'));
    plane.failing.add(DOCUMENT);
    await pressSave();
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.getByRole('alert')).toBeInTheDocument();
  });

  test('a right limited from the question is saved with its filter and not asked about again', async () => {
    serve({});
    view();
    await tick('read');
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Limit rows for user read on orders' }));
    const panel = await screen.findByTestId('sidepanel');
    await userEvent.selectOptions(within(panel).getByLabelText('Owner column for Row filter'), 'customer_id');
    await userEvent.click(within(panel).getByRole('button', { name: 'Owner only' }));
    await userEvent.click(within(panel).getByRole('checkbox', { name: /all columns/i }));
    await userEvent.click(within(panel).getByRole('button', { name: 'Save permission' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1));
    expect(vi.mocked(api.put).mock.calls[0][1]).toMatchObject({ filter: OWN, columns: '*' });
    await waitFor(() => expect(screen.getByRole('button', { name: 'Save rules' })).toBeDisabled());
  });

  test('the question says who gets it and that an old limit does not come back', async () => {
    serve({});
    view();
    await userEvent.click(await screen.findByRole('checkbox', { name: 'orders anon read' }));
    await tick('read');
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('These rights are saved without a row filter, a column limit or presets (values filled in for the user). If one was there before, it does not come back.');
    expect(dialog).toHaveTextContent('orders · user (every signed-in user) · Read: all rows and all columns.');
    expect(dialog).toHaveTextContent('orders · anon (anyone, without signing in) · Read: all rows and all columns.');
  });
});

// Between the question and its answer another person may change the same rules.
describe('the rules are read again when all rows are allowed (EXC-1616)', () => {
  const all = { filter: {}, columns: '*' };
  const own = { filter: OWN, columns: ['customer_id'] };
  const saved = (table: string) => (plane.routes[DOCUMENT] as { tables: Rules[] }).tables.find((e) => e.table === `public.${table}` && e.role === 'user')?.select;
  const elsewhere = (rule: unknown) => { plane.routes[DOCUMENT] = { ...EMPTY, tables: [{ table: 'public.orders', role: 'user', select: rule }] }; };
  const tickCustomers = async () => userEvent.click(await screen.findByRole('checkbox', { name: 'customers user read' }));
  const allow = async () => { await userEvent.click(screen.getByRole('button', { name: 'Allow all rows' })); await settle(); };
  // Every read of the rules from now on waits until the returned function is called.
  const hold = () => {
    let free = () => {};
    const gate = new Promise<void>((resolve) => { free = resolve; });
    const real = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation((async (url: string) => { if (url === DOCUMENT) await gate; return real(url); }) as never);
    return () => free();
  };

  test('a filter saved by another person while the question is open is not written over', async () => {
    serve({});
    view();
    await tick('read');
    await screen.findByRole('dialog');
    elsewhere(own);
    await allow();
    expect(api.put).not.toHaveBeenCalled();
    expect(saved('orders')).toEqual(own);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('another right of the same question is still saved when one fell away', async () => {
    serve({});
    view('customers');
    await tickCustomers();
    await tick('read');
    await screen.findByRole('dialog');
    elsewhere(own);
    await allow();
    expect(saved('orders')).toEqual(own);
    expect(saved('customers')).toEqual(all);
  });

  test('a right another person took away meanwhile is asked about, not opened', async () => {
    serve({ select: own });
    view('customers');
    await userEvent.dblClick(await box('read'));
    await tickCustomers();
    await pressSave();
    expect(await screen.findByRole('dialog')).not.toHaveTextContent('orders');
    elsewhere(undefined);
    await allow();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog')).toHaveTextContent('orders');
  });

  test('the rules cannot be read at the confirm: nothing is sent', async () => {
    serve({});
    view();
    await tick('read');
    await screen.findByRole('dialog');
    plane.failing.add(DOCUMENT);
    await allow();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('alert')).toBeInTheDocument();
  });

  test('cancel while the second read hangs: nothing is sent', async () => {
    serve({});
    view();
    await tick('read');
    await screen.findByRole('dialog');
    const free = hold();
    await allow();
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    free();
    await settle();
    expect(api.put).not.toHaveBeenCalled();
    expect(await box('read')).toBeChecked();
  });

  test('the first read hangs: the button says so, cannot be pressed twice, nothing is sent', async () => {
    serve({});
    view();
    await userEvent.click(await box('read'));
    const free = hold();
    await pressSave();
    expect(screen.getByRole('button', { name: 'Saving…' })).toBeDisabled();
    expect(api.put).not.toHaveBeenCalled();
    free();
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
  });

  test('the second of two saves is refused: the first stays, the reason shows, the tick is kept', async () => {
    serve({});
    const real = vi.mocked(api.put).getMockImplementation()!;
    vi.mocked(api.put).mockImplementation(((url: string, rule: unknown) => (url.includes('customers')
      ? Promise.reject(Object.assign(new Error('x'), { response: { status: 507, data: { error: 'disk full' } } }))
      : real(url, rule))) as never);
    view('customers');
    await userEvent.click(await box('read'));
    await tickCustomers();
    await pressSave();
    await screen.findByRole('dialog');
    await allow();
    expect(screen.getByTestId('api-access-error')).toHaveTextContent('disk full');
    expect(saved('orders')).toEqual(all);
    expect(saved('customers')).toBeUndefined();
    expect(screen.getByRole('checkbox', { name: 'customers user read' })).toBeChecked();
  });

  test('limiting one table leaves the other closed and still ticked', async () => {
    serve({});
    view('customers');
    await userEvent.click(await box('read'));
    await tickCustomers();
    await pressSave();
    await userEvent.click(await screen.findByRole('button', { name: 'Limit rows for user read on orders' }));
    expect(await screen.findByTestId('sidepanel')).toBeInTheDocument();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('checkbox', { name: 'customers user read' })).toBeChecked();
  });
});
