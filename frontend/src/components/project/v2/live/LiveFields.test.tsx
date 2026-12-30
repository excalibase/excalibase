import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { calledWith, database, plane, renderTab, resetPlane, settle } from '../../../services/v2/dbTabTestKit';
import { RealtimeV2 } from '../RealtimeV2';
import { LiveCollections } from './LiveCollections';

// EXC-1399: fields are changed where they are, the page reads again, a Viewer sees what is live.
vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const BASE = '/provision/p1/documentdb';
const DECLARED = `${BASE}/collections/`;
const CHECK = `${BASE}/live-check`;
const EXISTING = '/projects/p1/documentdb/databases/app/collections';
const SAMPLE = `${EXISTING}/orders/sample`;
const RULES = '/provision/p1/permissions/';
const ORDERS = `${BASE}/collections/orders`;
const READERS = `${ORDERS}/readers/`;
const full = (role: string) => ({ table: 'app.orders', role, select: { filter: {}, columns: '*' } });
const refusal = (status: number, error: string) => Object.assign(new Error('x'), { response: { status, data: { error } } });
const orders = (fields: Record<string, string>) => ({ collections: [{ name: 'orders', fields }] });

beforeEach(() => {
  resetPlane();
  vi.mocked(api.put).mockReset().mockResolvedValue({ data: {} } as never);
  vi.mocked(api.patch).mockReset().mockResolvedValue({ data: {} } as never);
  plane.routes[DECLARED] = orders({ title: 'string', total: 'int' });
  plane.routes[CHECK] = { database: 'app', sqlTables: ['public.customers'], edgeTables: [], sqlFunctions: [], realtimeSetUp: true, advice: '' };
  plane.routes[EXISTING] = { collections: [{ name: 'orders', type: 'collection' }] };
  plane.routes[SAMPLE] = { documents: [{ _id: { $oid: 'a' }, title: 't', total: { $numberInt: '1' }, note: 'n' }] };
  plane.routes[RULES] = { projectId: 'p1', version: 1, tables: [], functions: [], functionPermissions: [] };
  plane.routes['/provision/p1'] = database({ documentDb: true });
  plane.routes['/projects/p1/realtime/tables'] = [{ schema: 'public', table: 't1', enabled: false }];
});

const open = async () => {
  renderTab(<LiveCollections projectId="p1" />, '/project/p1');
  await screen.findByTestId('live-row-orders');
};
const openFields = async () => {
  await open();
  await userEvent.click(screen.getByRole('button', { name: 'Fields of orders' }));
  await screen.findByTestId('field-consequences');
};
const save = () => screen.getByRole('button', { name: 'Save fields' });

describe('the fields of a live collection', () => {
  test('a field is added without switching off, and only the change is sent', async () => {
    await openFields();
    expect(screen.getByRole('checkbox', { name: /title/ })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: /note/ })).not.toBeChecked();
    expect(save()).toBeDisabled();
    await userEvent.click(screen.getByRole('checkbox', { name: /note/ }));
    expect(screen.getByTestId('field-consequences')).not.toHaveTextContent('closes every');
    await userEvent.click(save());
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith(ORDERS, { add: { note: 'string' }, remove: [] }));
    expect(api.delete).not.toHaveBeenCalled();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('taking a field out or retyping one says that it closes subscriptions', async () => {
    await openFields();
    await userEvent.click(screen.getByRole('checkbox', { name: /title/ }));
    await userEvent.selectOptions(screen.getByLabelText('Type of total'), 'double');
    expect(screen.getByTestId('field-consequences')).toHaveTextContent('closes every open subscription');
    await userEvent.click(save());
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith(ORDERS, { add: { total: 'double' }, remove: ['title', 'total'] }));
  });

  test('a field added by name, and a field another admin added meanwhile is left alone', async () => {
    await openFields();
    plane.routes[DECLARED] = orders({ title: 'string', total: 'int', theirs: 'string' });
    await userEvent.type(screen.getByLabelText('New field'), 'mine');
    await userEvent.click(screen.getByRole('button', { name: 'Add field' }));
    await userEvent.click(save());
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith(ORDERS, { add: { mine: 'string' }, remove: [] }));
  });

  test('a panel opened on an old page lists what the server holds now', async () => {
    await open();
    plane.routes[DECLARED] = orders({ title: 'string', total: 'int', theirs: 'string' });
    await userEvent.click(screen.getByRole('button', { name: 'Fields of orders' }));
    expect(await screen.findByRole('checkbox', { name: /theirs/ })).toBeChecked();
  });

  test('fields that cannot be read again are not offered for saving', async () => {
    await open();
    plane.failing.add(DECLARED);
    await userEvent.click(screen.getByRole('button', { name: 'Fields of orders' }));
    await settle();
    expect(screen.queryByRole('button', { name: 'Save fields' })).not.toBeInTheDocument();
  });

  test('a sample that cannot be read still lets the declared fields be changed', async () => {
    plane.failing.add(SAMPLE);
    await openFields();
    await userEvent.click(screen.getByRole('checkbox', { name: /total/ }));
    await userEvent.click(save());
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith(ORDERS, { add: {}, remove: ['total'] }));
  });

  test('a refused change is said and the panel stays', async () => {
    vi.mocked(api.patch).mockRejectedValue(refusal(422, 'a saved rule still names total'));
    await openFields();
    await userEvent.click(screen.getByRole('checkbox', { name: /total/ }));
    await userEvent.click(save());
    expect(await screen.findByText('a saved rule still names total')).toBeInTheDocument();
    expect(screen.getByTestId('field-consequences')).toBeInTheDocument();
  });

  test('clicked twice while the server works, it is sent once', async () => {
    vi.mocked(api.patch).mockReturnValue(new Promise(() => {}) as never);
    await openFields();
    await userEvent.click(screen.getByRole('checkbox', { name: /total/ }));
    await userEvent.dblClick(save());
    expect(api.patch).toHaveBeenCalledTimes(1);
  });

  test('more than 200 fields cannot be saved', async () => {
    plane.routes[DECLARED] = orders(Object.fromEntries(Array.from({ length: 200 }, (_, i) => [`f${i}`, 'string'])));
    await openFields();
    await userEvent.type(screen.getByLabelText('New field'), 'more');
    await userEvent.click(screen.getByRole('button', { name: 'Add field' }));
    expect(save()).toBeDisabled();
  });
});

describe('who reads and writes an added field', () => {
  const panel = () => screen.getByTestId('field-consequences');
  const rule = (role: string, extra: object) => ({ table: 'app.orders', role, ...extra });
  const writes = (columns: '*' | string[]) => ({ insert: { check: {}, columns }, update: { filter: {}, columns } });

  test('a public collection with an insert rule for all fields names the public and the rule', async () => {
    plane.routes[RULES] = { tables: [full('anon'), full('user'), rule('anon', { insert: { check: {}, columns: '*' }, delete: { filter: {} } })] };
    await openFields();
    await waitFor(() => expect(panel()).toHaveTextContent('Who reads it now: Anyone with the public key. They read an added field too.'));
    expect(panel()).toHaveTextContent('Write rules for all fields, so an added field can be written at once: anon insert.');
    expect(panel()).not.toHaveTextContent('anon delete');
  });

  test('nobody reading and no write rule are both said', async () => {
    await openFields();
    await waitFor(() => expect(panel()).toHaveTextContent('Who reads it now: Nobody (secret keys only).'));
    expect(panel()).toHaveTextContent('No write rule covers an added field.');
  });

  test('rules for named fields only do not cover an added field', async () => {
    plane.routes[RULES] = { tables: [rule('user', { select: { filter: {}, columns: ['title'] }, ...writes(['title']) })] };
    await openFields();
    await waitFor(() => expect(panel()).toHaveTextContent('Who reads it now: Custom rules (set through the API). No read rule covers an added field.'));
    expect(panel()).toHaveTextContent('No write rule covers an added field.');
  });

  test('of custom rules, those for all fields are named', async () => {
    plane.routes[RULES] = { tables: [
      rule('member', { select: { filter: { owner: { _eq: 'x' } }, columns: '*' }, ...writes('*') }),
      rule('user', { select: { filter: {}, columns: ['title'] } }),
      { ...rule('anon', writes('*')), table: 'app.items' },
    ] };
    await openFields();
    await waitFor(() => expect(panel()).toHaveTextContent('An added field is read under the rules of: member.'));
    expect(panel()).toHaveTextContent('can be written at once: member insert, member update.');
    expect(panel()).not.toHaveTextContent('anon');
  });

  test('while the rules cannot be read a field cannot be added, and can still be taken out', async () => {
    plane.failing.add(RULES);
    await openFields();
    await waitFor(() => expect(panel()).toHaveTextContent('who would read or write an added field is not known'));
    await userEvent.click(screen.getByRole('checkbox', { name: /note/ }));
    expect(save()).toBeDisabled();
    await userEvent.click(screen.getByRole('checkbox', { name: /note/ }));
    await userEvent.click(screen.getByRole('checkbox', { name: /total/ }));
    expect(save()).toBeEnabled();
  });

  test('rules that have not answered yet are said to be on their way, and nothing is added meanwhile', async () => {
    const get = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(((url: string) => (url === RULES ? new Promise(() => {}) : get(url))) as never);
    await openFields();
    expect(panel()).toHaveTextContent('Reading who may read and write');
    await userEvent.click(screen.getByRole('checkbox', { name: /note/ }));
    expect(save()).toBeDisabled();
  });
});

describe('a page that was open for a while', () => {
  test('it reads the rules again by itself, and Nobody is then sent', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await open();
      const who = await screen.findByRole('combobox', { name: 'Who can read orders' });
      expect(who).toHaveValue('nobody');
      plane.routes[RULES] = { tables: [full('anon'), full('user')] };
      await act(async () => { await vi.advanceTimersByTimeAsync(6_000); });
      await waitFor(() => expect(who).toHaveValue('public'));
      await userEvent.setup({ advanceTimers: vi.advanceTimersByTime }).selectOptions(who, 'nobody');
      await waitFor(() => expect(api.put).toHaveBeenCalledWith(READERS, { readers: 'nobody' }));
    } finally {
      vi.useRealTimers();
    }
  });

  test('Nobody refused while paused or busy says that it was not changed and who still reads', async () => {
    plane.routes[RULES] = { tables: [full('anon'), full('user')] };
    vi.mocked(api.put).mockRejectedValue(refusal(409, 'project p1 is PAUSED; project is not active'));
    await open();
    await userEvent.selectOptions(await screen.findByRole('combobox', { name: 'Who can read orders' }), 'nobody');
    const said = await screen.findByRole('alert');
    expect(said).toHaveTextContent('Not changed');
    expect(said).toHaveTextContent('Anyone with the public key');
    expect(said).toHaveTextContent('project p1 is PAUSED');
    expect(said).toHaveTextContent('Try again');
  });
});

describe('a Viewer', () => {
  test('sees what is live and no SQL counter, and can change nothing', async () => {
    plane.role = 'viewer';
    renderTab(<RealtimeV2 />, '/project/p1');
    expect(await screen.findByTestId('live-names')).toHaveTextContent('orders');
    expect(screen.queryByTestId('realtime-counter')).not.toBeInTheDocument();
    expect(within(screen.getByTestId('live-collections')).queryByRole('button')).not.toBeInTheDocument();
  });

  test('a list that cannot be read says so', async () => {
    plane.role = 'viewer';
    plane.failing.add(DECLARED);
    renderTab(<LiveCollections projectId="p1" />, '/project/p1');
    await settle();
    plane.failing.delete(DECLARED);
    await userEvent.click(await screen.findByRole('button', { name: 'Try again' }));
    expect(await screen.findByTestId('live-names')).toHaveTextContent('orders');
    expect(calledWith('live-check')).toBe(false);
  });
});
