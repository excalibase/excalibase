import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { ApiAccessView } from './ApiAccessView';
import { plane, renderTab, resetPlane, settle } from '../dbTabTestKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const COLUMNS = '/schema/p1/tables/orders/columns';
const OWN = { customer_id: { _eq: 'X-Excalibase-User-Id' } };
const column = { name: 'customer_id', dataType: 'uuid', nullable: false, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 1 };
const RULES = '/provision/p1/permissions/';
const rules = (tables: unknown[]) => { plane.routes[RULES] = { projectId: 'p1', version: 1, functions: [], functionPermissions: [], tables }; };
const serve = (tables: unknown[], schema = 'public') => {
  rules(tables);
  plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1' };
  return renderTab(<ApiAccessView projectId="p1" tables={[{ name: 'orders', schema }]} />);
};
const row = async (role: string) => (await screen.findByRole('checkbox', { name: `orders ${role} read` })).closest('tr')!;
const editRead = async () => userEvent.click(await screen.findByRole('button', { name: 'Edit read rule of user on orders' }));
const readAll = { table: 'public.orders', role: 'user', select: { filter: {}, columns: '*' } };
// The next reads of the columns fail with this answer.
const refuse = (status: number, error: string) => {
  const real = vi.mocked(api.get).getMockImplementation()!;
  vi.mocked(api.get).mockImplementation((async (url: string) => { if (url === COLUMNS) throw Object.assign(new Error('x'), { response: { status, data: { error } } }); return real(url); }) as never);
  return () => vi.mocked(api.get).mockImplementation(real);
};

beforeEach(resetPlane);

describe('the last column says what the role may read (EXC-1620)', () => {
  test('a role with no right at all is not said to read all rows', async () => {
    serve([readAll]);
    expect(await row('anon')).toHaveTextContent('no rights');
    expect(await row('anon')).not.toHaveTextContent(/all rows/);
  });
  test('a role with some rights but not read is told apart', async () => {
    serve([{ table: 'public.orders', role: 'user', insert: { check: {}, columns: '*' } }]);
    expect(await row('user')).toHaveTextContent('no right to read');
    expect(await row('user')).not.toHaveTextContent(/all rows/);
  });
  test('a read without a filter is named where it stands', async () => {
    serve([readAll]);
    expect(await row('user')).toHaveTextContent('reads all rows, no filter');
  });
  test('a read with a filter shows the filter as before', async () => {
    serve([{ ...readAll, select: { filter: OWN, columns: '*' } }]);
    expect(await row('user')).toHaveTextContent(JSON.stringify(OWN));
    expect(await row('user')).not.toHaveTextContent(/all rows|no right/);
  });
  test('a taken out tick that is not saved still says what is open now', async () => {
    serve([readAll]);
    await userEvent.click(within(await row('user')).getByRole('checkbox', { name: 'orders user read' }));
    expect(await row('user')).toHaveTextContent('reads all rows, no filter');
  });
  test('a MySQL table is read under its own schema', async () => {
    serve([{ ...readAll, table: 'app.orders' }], 'app');
    expect(await row('user')).toHaveTextContent('reads all rows, no filter');
    expect(await row('anon')).toHaveTextContent('no rights');
  });
});

describe('an editor whose columns cannot be read (EXC-1620)', () => {
  test('"Edit" says what happened, and Try again opens the editor', async () => {
    serve([readAll]);
    plane.routes[COLUMNS] = [column];
    const heal = refuse(500, 'The server said no');
    await editRead();
    const panel = await screen.findByTestId('sidepanel');
    expect(await within(panel).findByRole('alert')).toHaveTextContent('The server said no');
    expect(panel).toHaveTextContent('No rule was changed.');
    expect(within(panel).queryByRole('button', { name: 'Save permission' })).not.toBeInTheDocument();
    expect(within(panel).queryByRole('button', { name: 'Remove permission' })).not.toBeInTheDocument();
    heal();
    await userEvent.click(within(panel).getByRole('button', { name: 'Try again' }));
    expect(await screen.findByRole('button', { name: 'Save permission' })).toBeInTheDocument();
    expect(api.put).not.toHaveBeenCalled();
  });
  test('"Limit rows" says it too, saves nothing and keeps the tick', async () => {
    serve([]);
    plane.failing.add(COLUMNS);
    await userEvent.click(await screen.findByRole('checkbox', { name: 'orders user read' }));
    await userEvent.click(screen.getByRole('button', { name: 'Save rules' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Limit rows for user read on orders' }));
    await settle();
    expect(screen.getByTestId('sidepanel')).toHaveTextContent('The server said no');
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('checkbox', { name: 'orders user read' })).toBeChecked();
  });
  test('while the columns are read the panel says so', async () => {
    serve([readAll]);
    const real = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(((url: string) => (url === COLUMNS ? new Promise(() => {}) : real(url))) as never);
    await editRead();
    expect(await screen.findByTestId('sidepanel')).toHaveTextContent('Reading the rule and the columns of orders…');
    expect(screen.queryByRole('button', { name: 'Save permission' })).not.toBeInTheDocument();
  });
  test('a role refusal is told in words a person can use', async () => {
    serve([readAll]);
    refuse(403, 'forbidden');
    await editRead();
    expect(await within(await screen.findByTestId('sidepanel')).findByRole('alert')).toHaveTextContent('Your role does not allow this');
  });
  test('the panel can be closed, the grid is as it was, and opening it again says it again', async () => {
    serve([readAll]);
    plane.failing.add(COLUMNS);
    await editRead();
    await userEvent.keyboard('{Escape}');
    expect(screen.queryByTestId('sidepanel')).not.toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'orders user read' })).toBeChecked();
    await editRead();
    expect(await screen.findByText('The server said no')).toBeInTheDocument();
  });
  test('the editor still opens with the rule in it', async () => {
    serve([{ ...readAll, select: { filter: OWN, columns: ['customer_id'] } }]);
    plane.routes[COLUMNS] = [column];
    await editRead();
    const panel = await screen.findByTestId('sidepanel');
    expect(await within(panel).findByRole('checkbox', { name: 'customer_id' })).toBeChecked();
    expect(within(panel).getByRole('button', { name: 'Save permission' })).toBeEnabled();
  });
});

describe('the editor holds the rule as it is now, not as the page had it (EXC-1620)', () => {
  const ownRows = { ...readAll, select: { filter: OWN, columns: '*' } };
  const slow = (path: string, ms: number) => {
    const real = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation((async (url: string) => { if (url === path) await new Promise((r) => setTimeout(r, ms)); return real(url); }) as never);
  };
  // Rules older than 10 seconds are read again when the editor opens.
  const elevenSecondsLater = () => { const now = Date.now(); return vi.spyOn(Date, 'now').mockImplementation(() => now + 11_000); };

  test.each([['the columns answer at once', COLUMNS, 0], ['the columns answer last', COLUMNS, 60], ['the rule answers last', RULES, 80]])('a filter another person saved is kept: %s', async (_, path, ms) => {
    serve([readAll]);
    plane.routes[COLUMNS] = [column];
    vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
    await screen.findByRole('button', { name: 'Edit read rule of user on orders' });
    rules([ownRows]);
    slow(path, ms);
    const clock = elevenSecondsLater();
    await editRead();
    await userEvent.click(await screen.findByRole('button', { name: 'Save permission' }));
    await waitFor(() => expect(api.put).toHaveBeenCalled());
    clock.mockRestore();
    expect(vi.mocked(api.put).mock.calls[0][1]).toMatchObject({ filter: OWN });
  });
  test('a later read of the rules does not take away what is typed', async () => {
    serve([ownRows]);
    plane.routes[COLUMNS] = [column];
    await editRead();
    await userEvent.type(await screen.findByLabelText('Row limit'), '5');
    const panel = screen.getByTestId('sidepanel');
    rules([readAll]);
    slow(RULES, 80);
    const clock = elevenSecondsLater();
    const reads = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === RULES).length;
    const before = reads();
    act(() => { window.dispatchEvent(new Event('visibilitychange')); });
    await waitFor(() => expect(reads()).toBe(before + 1));
    expect(screen.getByLabelText('Row limit')).toHaveValue(5);
    await settle();
    clock.mockRestore();
    expect(screen.getByLabelText('Row limit')).toHaveValue(5);
    expect(screen.getByTestId('sidepanel')).toBe(panel);
  });
});

describe('a table that anon reads is not called closed for another role (EXC-1620)', () => {
  const OPEN = 'But anyone can read all rows without signing in (anon).';
  const ALL = { select: { filter: {}, columns: '*' } };
  const LIMITED = { select: { filter: OWN, columns: '*' } };
  test.each([
    ['user has nothing', ALL, {}, true], ['user only inserts', ALL, { insert: { check: {}, columns: '*' } }, true], ['user has a filter', ALL, LIMITED, true],
    ['both read all rows', ALL, ALL, false], ['anon has a filter', LIMITED, {}, false], ['nobody reads', {}, {}, false],
  ])('%s', async (_, anon, user, said) => {
    serve([{ table: 'public.orders', role: 'anon', ...anon }, { table: 'public.orders', role: 'user', ...user }]);
    expect((await row('user')).textContent?.includes(OPEN)).toBe(said);
    expect(await row('anon')).not.toHaveTextContent(OPEN);
  });
});
