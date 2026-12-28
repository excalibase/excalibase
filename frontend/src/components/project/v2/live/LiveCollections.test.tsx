import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { database, plane, renderTab, resetPlane, settle, calledWith } from '../../../services/v2/dbTabTestKit';
import { RealtimeV2 } from '../RealtimeV2';
import { DocumentApiAccess } from '../../../services/v2/data/DocumentApiAccess';
import { LiveCollections } from './LiveCollections';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const BASE = '/provision/p1/documentdb';
const DECLARED = `${BASE}/collections/`;
const CHECK = `${BASE}/live-check`;
const EXISTING = '/projects/p1/documentdb/databases/app/collections';
const SAMPLE = `${EXISTING}/orders/sample`;
const RULES = '/provision/p1/permissions/';
const READERS = `${BASE}/collections/orders/readers/`;
const check = (extra = {}) => ({ database: 'app', sqlTables: [], edgeTables: [], sqlFunctions: [], realtimeSetUp: true, advice: '', ...extra });
const full = (role: string) => ({ table: 'app.orders', role, select: { filter: {}, columns: '*' } });
const refusal = (status: number, error: string) => Object.assign(new Error('x'), { response: { status, data: { error } } });

beforeEach(() => {
  resetPlane();
  plane.routes[DECLARED] = { collections: [] };
  plane.routes[CHECK] = check();
  plane.routes[EXISTING] = { collections: [{ name: 'orders', type: 'collection' }, { name: 'my-notes', type: 'collection' }] };
  plane.routes[SAMPLE] = { documents: [{ _id: { $oid: 'a' }, title: 't', passwordHash: 'x' }] };
  plane.routes[RULES] = { projectId: 'p1', version: 1, tables: [], functions: [], functionPermissions: [] };
  plane.routes['/provision/p1'] = database({ documentDb: true });
  plane.routes['/projects/p1/realtime/tables'] = [{ schema: 'public', table: 't1', enabled: false }];
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
});

const open = async () => {
  renderTab(<LiveCollections projectId="p1" />, '/project/p1');
  await screen.findByTestId('live-row-orders');
};
const live = () => {
  plane.routes[DECLARED] = { collections: [{ name: 'orders' }] };
};
const openForm = async () => {
  await open();
  await userEvent.click(screen.getByRole('button', { name: 'Switch on orders' }));
  await screen.findByTestId('live-consequences');
};

test('collections stand in the order of the alphabet, one with a capital letter among them', async () => {
  plane.routes[EXISTING] = { collections: ['orders', 'Notes', 'apples'].map((name) => ({ name, type: 'collection' })) };
  await open();
  expect(screen.getAllByTestId(/^live-row-/).map((row) => row.dataset.testid)).toEqual(['live-row-apples', 'live-row-Notes', 'live-row-orders']);
});

describe('switching a collection on', () => {
  test('the sample proposes fields, secret names stay unticked, and only what is ticked is sent', async () => {
    await openForm();
    expect(screen.getByRole('checkbox', { name: /title/ })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: /passwordHash/ })).not.toBeChecked();
    const words = screen.getByTestId('live-consequences');
    expect(words).toHaveTextContent('A secret key sees every declared field');
    expect(words).toHaveTextContent('New fields stay hidden');
    expect(words).toHaveTextContent('not SQL tables');
    expect(api.put).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole('button', { name: 'Switch on' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(`${BASE}/collections/orders`, { id: 'objectId', fields: { title: 'string' } }));
    expect(api.post).not.toHaveBeenCalled();
  });

  test('an empty collection can be given fields by hand', async () => {
    plane.routes[SAMPLE] = { documents: [] };
    await openForm();
    await userEvent.type(screen.getByLabelText('New field'), 'owner');
    await userEvent.click(screen.getByRole('button', { name: 'Add field' }));
    await userEvent.click(screen.getByRole('button', { name: 'Switch on' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(`${BASE}/collections/orders`, { id: 'objectId', fields: { owner: 'string' } }));
  });

  test('of 500 fields 200 are sent at most, and ticking more blocks the button', async () => {
    plane.routes[SAMPLE] = { documents: [Object.fromEntries(Array.from({ length: 201 }, (_, i) => [`f${i}`, 'x']))] };
    await openForm();
    await userEvent.click(screen.getByRole('checkbox', { name: 'f200' }));
    expect(screen.getByRole('button', { name: 'Switch on' })).toBeDisabled();
  });

  test('an older project sets realtime up first, and a restart is asked for before it happens', async () => {
    plane.routes[CHECK] = check({ realtimeSetUp: false });
    vi.mocked(api.post).mockRejectedValueOnce(refusal(409, 'realtime needs the database restarted once (logical decoding is read only at start)'));
    await openForm();
    await userEvent.click(screen.getByRole('button', { name: 'Switch on' }));
    const restart = await screen.findByRole('button', { name: 'Restart the database and switch on' });
    expect(api.post).toHaveBeenLastCalledWith(`${BASE}/realtime`, { confirmRestart: false });
    expect(api.put).not.toHaveBeenCalled();
    await userEvent.click(restart);
    await waitFor(() => expect(api.put).toHaveBeenCalled());
    expect(api.post).toHaveBeenLastCalledWith(`${BASE}/realtime`, { confirmRestart: true });
  });

  test('a server that refuses is said, and the panel stays', async () => {
    vi.mocked(api.put).mockRejectedValue(refusal(409, 'another operation is running on this project'));
    await openForm();
    await userEvent.click(screen.getByRole('button', { name: 'Switch on' }));
    expect(await screen.findByText('another operation is running on this project')).toBeInTheDocument();
  });

  test('a collection someone else switched on in the meantime is not switched on again', async () => {
    vi.mocked(api.put).mockRejectedValue(refusal(409, 'this collection is switched on already: its fields and read rules were not changed'));
    await openForm();
    live();
    await userEvent.click(screen.getByRole('button', { name: 'Switch on' }));
    expect(await screen.findByText(/switched on already/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Switch on' })).toBeDisabled();
    expect(await screen.findByRole('button', { name: 'Switch off orders' })).toBeInTheDocument();
  });

  test('an edge function table is named as such and nobody is told to drop it', async () => {
    plane.routes[CHECK] = check({ edgeTables: ['nosql.todos'] });
    await open();
    const blocked = screen.getByTestId('live-blocked');
    expect(blocked).toHaveTextContent('edge function');
    expect(blocked).toHaveTextContent('nosql.todos');
    expect(blocked).not.toHaveTextContent(/drop/i);
    expect(screen.getByRole('button', { name: 'Switch on orders' })).toBeDisabled();
  });

  test('a tracked function stops the switch', async () => {
    plane.routes[CHECK] = check({ sqlFunctions: ['public.total'] });
    await open();
    expect(screen.getByTestId('live-blocked')).toHaveTextContent('public.total');
  });

  test('a sample that cannot be read sends nothing', async () => {
    plane.failing.add(SAMPLE);
    await open();
    await userEvent.click(screen.getByRole('button', { name: 'Switch on orders' }));
    expect(await screen.findByText('The server said no')).toBeInTheDocument();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('SQL tables stop the switch before the click', async () => {
    plane.routes[CHECK] = check({ sqlTables: ['public.customers'] });
    await open();
    expect(screen.getByTestId('live-blocked')).toHaveTextContent('public.customers');
    expect(screen.getByRole('button', { name: 'Switch on orders' })).toBeDisabled();
  });

  test('a name the declaration refuses is said before the click', async () => {
    await open();
    expect(screen.getByRole('button', { name: 'Switch on my-notes' })).toBeDisabled();
    expect(screen.getByTestId('live-row-my-notes')).toHaveTextContent('letters, digits and underscores');
  });

  test('a paused database or a silent server shows an error with a retry, not a switch', async () => {
    plane.failing.add(CHECK);
    renderTab(<LiveCollections projectId="p1" />, '/project/p1');
    expect(await screen.findByRole('button', { name: 'Try again' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Switch on/ })).not.toBeInTheDocument();
  });

  test.each(['developer', 'viewer'])('a %s is told who can, and nothing is asked of the server', async (role) => {
    plane.role = role;
    renderTab(<LiveCollections projectId="p1" />, '/project/p1');
    await settle();
    expect(screen.getByTestId('role-reason')).toHaveTextContent('Admin');
    expect(calledWith('documentdb')).toBe(false);
  });
});

describe('a live collection', () => {
  test('without a rule the page says nobody reads it', async () => {
    live();
    await open();
    expect(await screen.findByText(/No rule: browsers and signed-in users get nothing/)).toBeInTheDocument();
  });

  test('one call carries the choice, and public asks first', async () => {
    live();
    await open();
    const who = await screen.findByRole('combobox', { name: 'Who can read orders' });
    await userEvent.selectOptions(who, 'users');
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(READERS, { readers: 'users' }));
    vi.mocked(api.put).mockClear();
    await userEvent.selectOptions(who, 'public');
    expect(api.put).not.toHaveBeenCalled();
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Make public' }));
    await waitFor(() => expect(vi.mocked(api.put).mock.calls).toEqual([[READERS, { readers: 'public' }]]));
    expect(api.delete).not.toHaveBeenCalled();
  });

  test('"Nobody" sends only the choice from a page whose list is old', async () => {
    live();
    plane.routes[RULES] = { tables: [full('user')] };
    await open();
    const who = await screen.findByRole('combobox', { name: 'Who can read orders' });
    plane.routes[RULES] = { tables: [full('anon'), full('user')] };
    await userEvent.selectOptions(who, 'nobody');
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(READERS, { readers: 'nobody' }));
    expect(api.delete).not.toHaveBeenCalled();
  });

  test('a choice the server refuses is said, and what the server holds is shown', async () => {
    live();
    plane.routes[RULES] = { tables: [full('user')] };
    vi.mocked(api.put).mockRejectedValue(refusal(409, 'another operation is running on this project'));
    await open();
    const who = await screen.findByRole('combobox', { name: 'Who can read orders' });
    expect(screen.getByText(/Every signed-in user reads every document/)).toBeInTheDocument();
    await userEvent.selectOptions(who, 'nobody');
    expect(await screen.findByText('another operation is running on this project')).toBeInTheDocument();
    await waitFor(() => expect(who).toHaveValue('users'));
  });

  test('custom rules can always be closed, after a question, and nothing else is offered', async () => {
    live();
    plane.routes[RULES] = { tables: [{ table: 'app.orders', role: 'user', select: { filter: { title: { _eq: 'a' } }, columns: '*' } }] };
    await open();
    const who = await screen.findByRole('combobox', { name: 'Who can read orders' });
    expect(within(who).getAllByRole('option').map((o) => o.getAttribute('value'))).toEqual(['nobody', 'custom']);
    await userEvent.selectOptions(who, 'nobody');
    expect(api.put).not.toHaveBeenCalled();
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Remove read rules' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(READERS, { readers: 'nobody' }));
  });

  test('write rules are named beside who reads', async () => {
    live();
    plane.routes[RULES] = { tables: [{ table: 'app.orders', role: 'anon', insert: { check: {}, columns: '*' } }] };
    await open();
    expect(await screen.findByText(/Write rules also exist: anon insert/)).toBeInTheDocument();
  });

  test('switching off asks, says the last one gives SQL back, and removes that one only', async () => {
    live();
    await open();
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('SQL tables again');
    expect(dialog).toHaveTextContent('for reading and writing');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Switch off' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${BASE}/collections/orders`));
  });

  test('a dropped collection stays listed so it can be switched off', async () => {
    plane.routes[DECLARED] = { collections: [{ name: 'gone' }] };
    await open();
    expect(screen.getByTestId('live-row-gone')).toHaveTextContent('was dropped');
    expect(screen.getByRole('button', { name: 'Switch off gone' })).toBeEnabled();
  });
});

// Switching the last one off gives SQL back, and what is there then blocks switching on again.
describe('switching off the last live collection', () => {
  const askOff = async () => {
    await open();
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    return screen.findByRole('dialog');
  };

  test.each([
    ['own tables only', { sqlTables: ['public.customers'] }, ['public.customers']],
    ['tracked functions only', { sqlFunctions: ['public.total'] }, ['public.total']],
    ['an edge function table only', { edgeTables: ['nosql.todos'] }, ['nosql.todos']],
    ['own and edge function tables', { sqlTables: ['public.customers'], edgeTables: ['nosql.todos'] }, ['public.customers', 'nosql.todos']],
  ])('with %s they are named and nobody is told to drop or move anything', async (_, found, names) => {
    live();
    plane.routes[CHECK] = check(found);
    const warning = within(await askOff()).getByTestId('last-off-warning');
    for (const name of names) expect(warning).toHaveTextContent(name);
    expect(warning).not.toHaveTextContent(/drop|move|untrack/i);
  });

  // Holds back the answers for one list until go() is called.
  const delayed = (url: string) => {
    const answer = vi.mocked(api.get).getMockImplementation()!;
    let go = () => {};
    const gate = new Promise<void>((resolve) => { go = resolve; });
    vi.mocked(api.get).mockImplementation((async (...args: Parameters<typeof api.get>) => {
      if (args[0] === url) await gate;
      return answer(...args);
    }) as typeof api.get);
    return async () => { await act(async () => go()); vi.mocked(api.get).mockImplementation(answer); };
  };

  test.each([['live check', CHECK], ['declared list', DECLARED]])('"Switch off" is held back while the %s is read again', async (_, url) => {
    live();
    await open();
    const go = delayed(url);
    plane.routes[CHECK] = check({ sqlTables: ['public.late'] });
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    const confirm = within(await screen.findByRole('dialog')).getByRole('button', { name: 'Switch off' });
    expect(confirm).toBeDisabled();
    await userEvent.click(confirm);
    expect(api.delete).not.toHaveBeenCalled();
    await go();
    await waitFor(() => expect(confirm).toBeEnabled());
    expect(screen.getByTestId('last-off-warning')).toHaveTextContent('public.late');
    expect(api.delete).not.toHaveBeenCalled();
  });

  test('closed and opened again, the lists are read again and the button waits again', async () => {
    live();
    const first = await askOff();
    await waitFor(() => expect(within(first).getByRole('button', { name: 'Switch off' })).toBeEnabled());
    await userEvent.click(within(first).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    const go = delayed(CHECK);
    plane.routes[CHECK] = check({ sqlTables: ['public.late'] });
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    const confirm = within(await screen.findByRole('dialog')).getByRole('button', { name: 'Switch off' });
    expect(confirm).toBeDisabled();
    await go();
    await waitFor(() => expect(confirm).toBeEnabled());
    expect(screen.getByTestId('last-off-warning')).toHaveTextContent('public.late');
    expect(api.delete).not.toHaveBeenCalled();
  });

  const confirmOf = async () => within(await screen.findByRole('dialog')).getByRole('button', { name: 'Switch off' });

  test('a list that never answers: the button stays held and Cancel still closes', async () => {
    live();
    await open();
    const go = delayed(CHECK);
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    expect(await confirmOf()).toBeDisabled();
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(api.delete).not.toHaveBeenCalled();
    await go();
  });

  test('a switch off the server refuses is said', async () => {
    live();
    vi.mocked(api.delete).mockRejectedValue(refusal(409, 'another operation is running on this project'));
    await askOff();
    const confirm = await confirmOf();
    await waitFor(() => expect(confirm).toBeEnabled());
    await userEvent.click(confirm);
    expect(await screen.findByText('another operation is running on this project')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('clicked twice while the server works, it is sent once', async () => {
    live();
    vi.mocked(api.delete).mockReturnValue(new Promise(() => {}) as never);
    await askOff();
    const confirm = await confirmOf();
    await waitFor(() => expect(confirm).toBeEnabled());
    await userEvent.dblClick(confirm);
    expect(api.delete).toHaveBeenCalledTimes(1);
  });

  test('what would block switching on again is named before the click, with what to do', async () => {
    live();
    plane.routes[CHECK] = check({ sqlTables: ['public.customers'], edgeTables: ['nosql.todos'], sqlFunctions: ['public.total'] });
    const dialog = await askOff();
    const warning = within(dialog).getByTestId('last-off-warning');
    expect(warning).toHaveTextContent('cannot be switched on again');
    expect(warning).toHaveTextContent('public.customers');
    expect(warning).toHaveTextContent('nosql.todos');
    expect(warning).toHaveTextContent('public.total');
    expect(warning).toHaveTextContent('switch a second collection on first');
    expect(api.delete).not.toHaveBeenCalled();
    const confirm = within(dialog).getByRole('button', { name: 'Switch off' });
    await waitFor(() => expect(confirm).toBeEnabled());
    await userEvent.click(confirm);
    await waitFor(() => expect(api.delete).toHaveBeenCalledTimes(1));
  });

  test('with only an edge function table nobody is told to drop anything', async () => {
    live();
    plane.routes[CHECK] = check({ edgeTables: ['nosql.todos'] });
    const warning = within(await askOff()).getByTestId('last-off-warning');
    expect(warning).toHaveTextContent('nosql.todos');
    expect(warning).not.toHaveTextContent(/drop|untrack/i);
  });

  test('a table made after the page was opened is named too', async () => {
    live();
    await open();
    plane.routes[CHECK] = check({ sqlTables: ['public.late'] });
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    expect(await screen.findByText(/public\.late/)).toBeInTheDocument();
  });

  test('the other one switched off by another admin makes this one the last, and it is said', async () => {
    plane.routes[DECLARED] = { collections: [{ name: 'orders' }, { name: 'notes' }] };
    plane.routes[CHECK] = check({ sqlTables: ['public.customers'] });
    await open();
    plane.routes[DECLARED] = { collections: [{ name: 'orders' }] };
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    expect(await screen.findByTestId('last-off-warning')).toHaveTextContent('public.customers');
  });

  test.each([['live check', CHECK], ['declared list', DECLARED]])('a %s that cannot be read when asked switches nothing off', async (_, url) => {
    live();
    await open();
    plane.failing.add(url);
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    expect(await screen.findByRole('button', { name: 'Try again' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Switch off/ })).not.toBeInTheDocument();
    expect(api.delete).not.toHaveBeenCalled();
  });

  test('without a table there is no warning', async () => {
    live();
    const dialog = await askOff();
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Switch off' })).toBeEnabled());
    expect(within(dialog).queryByTestId('last-off-warning')).not.toBeInTheDocument();
  });

  test('one of two can be switched on again, so there is no warning', async () => {
    plane.routes[DECLARED] = { collections: [{ name: 'orders' }, { name: 'notes' }] };
    plane.routes[CHECK] = check({ sqlTables: ['public.customers'] });
    expect(within(await askOff()).queryByTestId('last-off-warning')).not.toBeInTheDocument();
  });

  test('beside a table the form does not advise switching off and on again', async () => {
    plane.routes[DECLARED] = { collections: [{ name: 'notes' }] };
    plane.routes[CHECK] = check({ sqlTables: ['public.customers'] });
    await openForm();
    const words = screen.getByTestId('live-consequences');
    expect(words).not.toHaveTextContent('switch off, then on again');
    expect(words).toHaveTextContent('New fields stay hidden');
    expect(words).toHaveTextContent('could not be switched on again');
  });

  test('without a table the form still says how to add a field', async () => {
    await openForm();
    expect(screen.getByTestId('live-consequences')).toHaveTextContent('switch off, then on again');
  });
});

// What the box advises is the server's sentence: Studio words none of its own.
describe('the box that says why collections cannot be switched on', () => {
  const OWN = 'Drop or move your own tables and untrack your functions, or keep the documents in a separate project';
  const EDGE = 'Tables an edge function made hold its data: keep the documents in a separate project';
  const mixes = [
    ['own tables only', { sqlTables: ['public.customers'], advice: OWN }],
    ['tracked functions only', { sqlFunctions: ['public.total'], advice: OWN }],
    ['an edge function table only', { edgeTables: ['nosql.todos'], advice: EDGE }],
    ['own and edge function tables', { sqlTables: ['public.customers'], edgeTables: ['nosql.todos'], advice: EDGE }],
    ['a function and an edge function table', { sqlFunctions: ['public.total'], edgeTables: ['nosql.todos'], advice: EDGE }],
  ] as const;
  const advisesOnly = (box: HTMLElement, advice: string) => {
    expect(box).toHaveTextContent(advice);
    if (advice === EDGE) expect(box).not.toHaveTextContent(/drop|move your|untrack/i);
  };

  test.each(mixes)('with %s, before the first switch', async (_, found) => {
    plane.routes[CHECK] = check(found);
    await open();
    advisesOnly(screen.getByTestId('live-blocked'), found.advice);
  });

  test.each(mixes)('with %s, after the last live collection was switched off', async (_, found) => {
    live();
    plane.routes[CHECK] = check(found);
    vi.mocked(api.delete).mockImplementation((async () => {
      plane.routes[DECLARED] = { collections: [] };
      return { data: {} };
    }) as never);
    await open();
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    const confirm = within(await screen.findByRole('dialog')).getByRole('button', { name: 'Switch off' });
    await waitFor(() => expect(confirm).toBeEnabled());
    await userEvent.click(confirm);
    advisesOnly(await screen.findByTestId('live-blocked'), found.advice);
  });

  test('a table made between the check and the click: the server\'s refusal is shown, then the box', async () => {
    const said = `this project's API still serves SQL: tables an edge function made nosql.todos. ${EDGE}`;
    vi.mocked(api.put).mockImplementation((async () => {
      plane.routes[CHECK] = check({ edgeTables: ['nosql.todos'], advice: EDGE });
      throw refusal(409, said);
    }) as never);
    await openForm();
    await userEvent.click(screen.getByRole('button', { name: 'Switch on' }));
    expect(await screen.findByText(said)).toBeInTheDocument();
    advisesOnly(await screen.findByTestId('live-blocked'), EDGE);
  });
});

describe('switching off and on again beside tables', () => {
  const both = { sqlTables: ['public.customers'], edgeTables: ['nosql.todos'] };
  const offAndConfirm = async () => {
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    const confirm = within(await screen.findByRole('dialog')).getByRole('button', { name: 'Switch off' });
    await waitFor(() => expect(confirm).toBeEnabled());
    await userEvent.click(confirm);
  };

  test('with a second collection live, on again is offered and nothing is said to block', async () => {
    plane.routes[DECLARED] = { collections: [{ name: 'orders' }, { name: 'notes' }] };
    plane.routes[CHECK] = check(both);
    vi.mocked(api.delete).mockImplementation((async () => {
      plane.routes[DECLARED] = { collections: [{ name: 'notes' }] };
      return { data: {} };
    }) as never);
    await open();
    await offAndConfirm();
    await waitFor(() => expect(screen.getByRole('button', { name: 'Switch on orders' })).toBeEnabled());
    expect(screen.queryByTestId('live-blocked')).not.toBeInTheDocument();
  });

  test('the API access page warns the same way and gives no drop advice', async () => {
    live();
    plane.routes[CHECK] = check(both);
    renderTab(<DocumentApiAccess projectId="p1"><p>sql rules</p></DocumentApiAccess>, '/project/p1');
    await userEvent.click(await screen.findByRole('button', { name: 'Switch off orders' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('public.customers');
    expect(dialog).toHaveTextContent('nosql.todos');
    expect(dialog).not.toHaveTextContent(/drop|move your|untrack/i);
  });

  test('after a failed read and "Try again", asking again names what was made meanwhile', async () => {
    live();
    await open();
    plane.failing.add(CHECK);
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    const retry = await screen.findByRole('button', { name: 'Try again' });
    plane.failing.clear();
    plane.routes[CHECK] = check({ sqlTables: ['public.late'] });
    await userEvent.click(retry);
    await userEvent.click(await screen.findByRole('button', { name: 'Switch off orders' }));
    expect(await screen.findByTestId('last-off-warning')).toHaveTextContent('public.late');
    expect(api.delete).not.toHaveBeenCalled();
  });

  test.each(['developer', 'viewer'])('a %s gets no switch and no advice, and the check is not asked', async (role) => {
    plane.role = role;
    plane.routes[CHECK] = check(both);
    renderTab(<RealtimeV2 />, '/project/p1');
    await settle();
    await settle();
    expect(screen.queryByRole('button', { name: /^Switch (off|on) / })).not.toBeInTheDocument();
    expect(screen.queryByTestId('live-blocked')).not.toBeInTheDocument();
    expect(calledWith('live-check')).toBe(false);
  });
});

describe('the two pages', () => {
  test('Realtime lists collections and keeps the SQL tables only while nothing is live', async () => {
    renderTab(<RealtimeV2 />, '/project/p1');
    await screen.findByTestId('live-row-orders');
    expect(await screen.findByTestId('realtime-row-public-t1')).toBeInTheDocument();
  });

  test('once a collection is live the SQL tables and rules are gone from both pages', async () => {
    live();
    renderTab(<><RealtimeV2 /><DocumentApiAccess projectId="p1"><p>sql rules</p></DocumentApiAccess></>, '/project/p1');
    await screen.findAllByTestId('live-row-orders');
    await settle();
    expect(screen.queryByTestId('realtime-row-public-t1')).not.toBeInTheDocument();
    expect(screen.queryByText('sql rules')).not.toBeInTheDocument();
  });

  test('a developer is offered no SQL switch while a collection is live', async () => {
    plane.role = 'developer';
    live();
    renderTab(<><RealtimeV2 /><DocumentApiAccess projectId="p1"><p>sql rules</p></DocumentApiAccess></>, '/project/p1');
    await settle();
    await settle();
    expect(screen.queryByTestId('realtime-row-public-t1')).not.toBeInTheDocument();
    expect(screen.queryByTestId('realtime-counter')).not.toBeInTheDocument();
    expect(screen.queryByText('sql rules')).not.toBeInTheDocument();
  });
});
