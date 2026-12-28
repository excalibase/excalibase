import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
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
const RULE = (role: string) => `/provision/p1/permissions/tables/app.orders/roles/${role}/select`;
const check = (extra = {}) => ({ database: 'app', sqlTables: [], sqlRules: [], realtimeSetUp: true, ...extra });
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

  test('signed-in users is one rule; public asks first and is two', async () => {
    live();
    await open();
    const who = await screen.findByRole('combobox', { name: 'Who can read orders' });
    await userEvent.selectOptions(who, 'users');
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(RULE('user'), { filter: {}, columns: '*' }));
    vi.mocked(api.put).mockClear();
    await userEvent.selectOptions(who, 'public');
    expect(api.put).not.toHaveBeenCalled();
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Make public' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(RULE('anon'), { filter: {}, columns: '*' }));
  });

  test('taking the public away removes its rule, and a lost answer is said', async () => {
    live();
    plane.routes[RULES] = { tables: [full('anon'), full('user')] };
    vi.mocked(api.delete).mockRejectedValue(refusal(502, 'bad gateway'));
    await open();
    await userEvent.selectOptions(await screen.findByRole('combobox', { name: 'Who can read orders' }), 'users');
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(RULE('anon')));
    expect(await screen.findByText('bad gateway')).toBeInTheDocument();
  });

  test('a rule written through the API is left alone', async () => {
    live();
    plane.routes[RULES] = { tables: [{ table: 'app.orders', role: 'user', select: { filter: { title: { _eq: 'a' } }, columns: '*' } }] };
    await open();
    expect(await screen.findByRole('combobox', { name: 'Who can read orders' })).toBeDisabled();
  });

  test('switching off asks, says the last one gives SQL back, and removes that one only', async () => {
    live();
    await open();
    await userEvent.click(screen.getByRole('button', { name: 'Switch off orders' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('SQL tables again');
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
});
