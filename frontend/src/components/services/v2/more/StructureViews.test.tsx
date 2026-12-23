import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { database, plane, renderTab, resetPlane, settle } from '../dbTabTestKit';
import { ExtensionsView } from './ExtensionsView';
import { IndexesView } from './IndexesView';
import { FunctionsView } from './FunctionsView';
import { TriggersView } from './TriggersView';
import { TypesView } from './TypesView';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

beforeEach(() => {
  resetPlane();
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
  plane.routes['/provision/p1'] = database();
});

const confirmDialog = () => within(screen.getByRole('dialog'));

describe('extensions', () => {
  const EXT = [
    { name: 'pgcrypto', installedVersion: '1.3', defaultVersion: '1.3', schema: 'public', comment: 'crypto functions', canDisable: true },
    { name: 'postgis', installedVersion: null, defaultVersion: '3.4', schema: null, comment: null },
  ];

  test('lists installed and available, filters by search, and enables one', async () => {
    plane.routes['/schema/p1/extensions'] = EXT;
    renderTab(<ExtensionsView project={database()} />);
    expect(await screen.findByText('Installed (1)')).toBeInTheDocument();
    expect(screen.getByText('Available (1)')).toBeInTheDocument();
    expect(screen.getByText('No description')).toBeInTheDocument();
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search extensions' }), 'crypto');
    expect(screen.queryByText('postgis')).not.toBeInTheDocument();
    await userEvent.clear(screen.getByRole('searchbox', { name: 'Search extensions' }));
    await userEvent.click(screen.getByRole('button', { name: 'Enable postgis' }));
    expect(api.post).toHaveBeenCalledWith('/schema/p1/extensions', { name: 'postgis' });
  });

  test('an installed extension this project cannot remove has no Disable button', async () => {
    plane.routes['/schema/p1/extensions'] = [...EXT, { name: 'plpgsql', installedVersion: '1.0', defaultVersion: '1.0', schema: 'pg_catalog', comment: null, canDisable: false }];
    renderTab(<ExtensionsView project={database()} />);
    expect(await screen.findByText('Installed (2)')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Disable pgcrypto' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Disable plpgsql' })).not.toBeInTheDocument();
  });

  test('disabling needs the extension name typed, because it cascades', async () => {
    plane.routes['/schema/p1/extensions'] = EXT;
    renderTab(<ExtensionsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Disable pgcrypto' }));
    const confirm = confirmDialog().getByRole('button', { name: 'Disable extension' });
    expect(confirm).toBeDisabled();
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.type(confirmDialog().getByRole('textbox'), 'pgcrypto');
    await userEvent.click(confirm);
    expect(api.delete).toHaveBeenCalledWith('/schema/p1/extensions/pgcrypto', { params: { cascade: true } });
  });

  test('a failed load says so and can be retried', async () => {
    plane.failing.add('/schema/p1/extensions');
    renderTab(<ExtensionsView project={database()} />);
    expect(await screen.findByText('The extensions could not be loaded')).toBeInTheDocument();
    expect(screen.getByText('The server said no')).toBeInTheDocument();
    plane.failing.clear();
    plane.routes['/schema/p1/extensions'] = EXT;
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByText('Installed (1)')).toBeInTheDocument();
  });

  test('a failed enable shows the reason in the view', async () => {
    plane.routes['/schema/p1/extensions'] = EXT;
    vi.mocked(api.post).mockRejectedValue(Object.assign(new Error('x'), { response: { status: 400, data: { error: 'permission denied to create extension' } } }));
    renderTab(<ExtensionsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Enable postgis' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('permission denied to create extension');
  });
});

describe('indexes', () => {
  const TABLES = [{ name: 'orders', schema: 'public', type: 'BASE TABLE' }, { name: 'users', schema: 'public', type: 'BASE TABLE' }];
  const IDX = [{ name: 'orders_pkey', tableName: 'orders', columns: ['id'], unique: true, type: 'btree' }];

  test('asks for a table first, then lists its indexes', async () => {
    plane.routes['/schema/p1/tables'] = TABLES;
    plane.routes['/schema/p1/tables/orders/indexes'] = IDX;
    renderTab(<IndexesView project={database()} />);
    expect(await screen.findByText('Select a table to see its indexes')).toBeInTheDocument();
    await userEvent.selectOptions(screen.getByLabelText('Table'), 'orders');
    expect(await screen.findByText('orders_pkey')).toBeInTheDocument();
  });

  test('drops the index of the table it was listed under, even if the table picker moves meanwhile', async () => {
    plane.routes['/schema/p1/tables'] = TABLES;
    plane.routes['/schema/p1/tables/orders/indexes'] = IDX;
    plane.routes['/schema/p1/tables/users/indexes'] = [];
    renderTab(<IndexesView project={database()} />);
    await userEvent.selectOptions(await screen.findByLabelText('Table'), 'orders');
    await userEvent.click(await screen.findByRole('button', { name: 'Drop index orders_pkey' }));
    await userEvent.selectOptions(screen.getByLabelText('Table'), 'users');
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Drop index' }));
    expect(api.delete).toHaveBeenCalledWith('/schema/p1/indexes/orders_pkey', { params: { schema: 'public', table: 'orders' } });
  });

  test('creates an index from the chosen columns', async () => {
    plane.routes['/schema/p1/tables'] = TABLES;
    plane.routes['/schema/p1/tables/orders/indexes'] = IDX;
    plane.routes['/schema/p1/tables/orders/columns*'] = [{ name: 'id', dataType: 'integer' }, { name: 'email', dataType: 'text' }];
    renderTab(<IndexesView project={database()} />);
    await userEvent.selectOptions(await screen.findByLabelText('Table'), 'orders');
    await userEvent.click(await screen.findByRole('button', { name: 'New index' }));
    expect(screen.getByRole('button', { name: 'Create index' })).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Index name'), 'orders_email_idx');
    await userEvent.click(await screen.findByRole('checkbox', { name: /email/ }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Unique' }));
    await userEvent.click(screen.getByRole('button', { name: 'Create index' }));
    expect(api.post).toHaveBeenCalledWith('/schema/p1/indexes', { schema: 'public', type: 'btree', name: 'orders_email_idx', table: 'orders', columns: ['email'], unique: true });
  });
});

describe('functions', () => {
  const FN = [
    { name: 'total', schema: 'public', language: 'sql', returnType: 'numeric', argTypes: 'integer', volatility: 'STABLE', definition: 'SELECT 1' },
    { name: 'total', schema: 'public', language: 'sql', returnType: 'numeric', argTypes: 'text', volatility: 'STABLE', definition: 'SELECT 2' },
  ];

  test('overloads open and drop by their own signature', async () => {
    plane.routes['/schema/p1/functions*'] = FN;
    renderTab(<FunctionsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: /^total\(text\)/ }));
    expect(screen.getByText('SELECT 2')).toBeInTheDocument();
    expect(screen.queryByText('SELECT 1')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Drop total(integer)' }));
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Drop function' }));
    expect(api.delete).toHaveBeenCalledWith('/schema/p1/functions/total', { params: { argTypes: 'integer' } });
  });

  test('creates a function with the fields the old page had', async () => {
    plane.routes['/schema/p1/functions*'] = [];
    renderTab(<FunctionsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'New function' }));
    await userEvent.type(screen.getByLabelText('Function name'), 'order_total');
    await userEvent.selectOptions(screen.getByLabelText('Language'), 'sql');
    await userEvent.clear(screen.getByLabelText('Returns'));
    await userEvent.type(screen.getByLabelText('Returns'), 'numeric');
    await userEvent.type(screen.getByLabelText('Arguments'), 'p integer');
    await userEvent.selectOptions(screen.getByLabelText('Volatility'), 'IMMUTABLE');
    await userEvent.type(screen.getByLabelText('Function body'), 'SELECT 1');
    await userEvent.click(screen.getByRole('button', { name: 'Create function' }));
    expect(api.post).toHaveBeenCalledWith('/schema/p1/functions', { schema: 'public', volatility: 'IMMUTABLE', name: 'order_total', language: 'sql', returnType: 'numeric', args: 'p integer', body: 'SELECT 1' });
  });

  test('a MySQL project is told why functions are not tracked', async () => {
    renderTab(<FunctionsView project={database({ databaseType: 'MYSQL' })} />);
    expect(await screen.findByText('Tracked functions are not offered on MySQL')).toBeInTheDocument();
    await settle();
    expect(screen.queryByRole('button', { name: 'New function' })).not.toBeInTheDocument();
  });
});

describe('triggers', () => {
  const TR = [{ name: 'set_updated', table: 'orders', schema: 'public', event: 'UPDATE', timing: 'BEFORE', forEachRow: true, function: 'touch', enabled: true }];

  test('lists triggers by table and drops the one that was clicked', async () => {
    plane.routes['/schema/p1/triggers*'] = TR;
    renderTab(<TriggersView project={database()} />);
    expect(await screen.findByText('set_updated')).toBeInTheDocument();
    expect(screen.getByText('enabled')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Drop trigger set_updated' }));
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Drop trigger' }));
    expect(api.delete).toHaveBeenCalledWith('/schema/p1/triggers/set_updated', { params: { table: 'orders' } });
  });

  test('creates a trigger from a table, event, timing and function', async () => {
    plane.routes['/schema/p1/triggers*'] = [];
    plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'public', type: 'BASE TABLE' }];
    plane.routes['/schema/p1/functions*'] = [{ name: 'touch', schema: 'public', language: 'plpgsql', returnType: 'trigger', argTypes: '', volatility: 'VOLATILE', definition: '' }];
    renderTab(<TriggersView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'New trigger' }));
    await userEvent.type(screen.getByLabelText('Trigger name'), 'orders_touch');
    await userEvent.selectOptions(await screen.findByRole('option', { name: 'orders' }).then(() => screen.getByLabelText('Table')), 'orders');
    await userEvent.selectOptions(screen.getByLabelText('Event'), 'DELETE');
    await userEvent.selectOptions(screen.getByLabelText('Timing'), 'AFTER');
    await userEvent.selectOptions(screen.getByLabelText('Function'), 'touch');
    await userEvent.click(screen.getByRole('button', { name: 'Create trigger' }));
    expect(api.post).toHaveBeenCalledWith('/schema/p1/triggers', { schema: 'public', name: 'orders_touch', table: 'orders', event: 'DELETE', timing: 'AFTER', function: 'touch' });
  });

  test('says when there are none', async () => {
    plane.routes['/schema/p1/triggers*'] = [];
    renderTab(<TriggersView project={database()} />);
    expect(await screen.findByText('No triggers yet')).toBeInTheDocument();
  });
});

describe('types', () => {
  test('shows enum values and says when there are no types', async () => {
    plane.routes['/schema/p1/types*'] = [{ name: 'mood', schema: 'public', type: 'enum', values: ['happy', 'sad'] }, { name: 'pt', schema: 'public', type: 'composite', values: [] }];
    const { unmount } = renderTab(<TypesView project={database()} />);
    expect(await screen.findByText('happy')).toBeInTheDocument();
    expect(screen.getByText('composite')).toBeInTheDocument();
    unmount();
    plane.routes['/schema/p1/types*'] = [];
    renderTab(<TypesView project={database()} />);
    expect(await screen.findByText('No user-defined types yet')).toBeInTheDocument();
  });

  test('a failed load is an error, not an empty list', async () => {
    plane.failing.add('/schema/p1/types');
    renderTab(<TypesView project={database()} />);
    expect(await screen.findByText('The types could not be loaded')).toBeInTheDocument();
    expect(screen.queryByText('No user-defined types yet')).not.toBeInTheDocument();
  });
});

const refusal = (error: string) => Object.assign(new Error('x'), { response: { status: 400, data: { error } } });

describe('a failed drop does not leave its error under the next dialog', () => {
  test('triggers', async () => {
    plane.routes['/schema/p1/triggers*'] = [
      { name: 't_a', table: 'orders', schema: 'public', event: 'UPDATE', timing: 'BEFORE', forEachRow: true, function: 'f', enabled: true },
      { name: 't_b', table: 'orders', schema: 'public', event: 'UPDATE', timing: 'BEFORE', forEachRow: true, function: 'f', enabled: true },
    ];
    vi.mocked(api.delete).mockRejectedValueOnce(refusal('t_a is busy'));
    renderTab(<TriggersView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Drop trigger t_a' }));
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Drop trigger' }));
    expect(await confirmDialog().findByRole('alert')).toHaveTextContent('t_a is busy');
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Cancel' }));
    await userEvent.click(screen.getByRole('button', { name: 'Drop trigger t_b' }));
    expect(confirmDialog().queryByRole('alert')).not.toBeInTheDocument();
  });

  test('functions', async () => {
    plane.routes['/schema/p1/functions*'] = [
      { name: 'f_a', schema: 'public', language: 'sql', returnType: 'int', argTypes: '', volatility: 'STABLE', definition: '' },
      { name: 'f_b', schema: 'public', language: 'sql', returnType: 'int', argTypes: '', volatility: 'STABLE', definition: '' },
    ];
    vi.mocked(api.delete).mockRejectedValueOnce(refusal('f_a is used'));
    renderTab(<FunctionsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Drop f_a()' }));
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Drop function' }));
    expect(await confirmDialog().findByRole('alert')).toHaveTextContent('f_a is used');
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Cancel' }));
    await userEvent.click(screen.getByRole('button', { name: 'Drop f_b()' }));
    expect(confirmDialog().queryByRole('alert')).not.toBeInTheDocument();
  });

  test('extensions', async () => {
    plane.routes['/schema/p1/extensions'] = [
      { name: 'ext_a', installedVersion: '1', defaultVersion: '1', schema: 'public', comment: null, canDisable: true },
      { name: 'ext_b', installedVersion: '1', defaultVersion: '1', schema: 'public', comment: null, canDisable: true },
    ];
    vi.mocked(api.delete).mockRejectedValueOnce(refusal('ext_a is required'));
    renderTab(<ExtensionsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Disable ext_a' }));
    await userEvent.type(confirmDialog().getByRole('textbox'), 'ext_a');
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Disable extension' }));
    expect(await confirmDialog().findByRole('alert')).toHaveTextContent('ext_a is required');
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Cancel' }));
    await userEvent.click(screen.getByRole('button', { name: 'Disable ext_b' }));
    expect(confirmDialog().queryByRole('alert')).not.toBeInTheDocument();
  });

  test('indexes', async () => {
    plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'public', type: 'BASE TABLE' }];
    plane.routes['/schema/p1/tables/orders/indexes'] = [
      { name: 'i_a', tableName: 'orders', columns: ['a'], unique: false, type: 'btree' },
      { name: 'i_b', tableName: 'orders', columns: ['b'], unique: false, type: 'btree' },
    ];
    vi.mocked(api.delete).mockRejectedValueOnce(refusal('i_a backs a constraint'));
    renderTab(<IndexesView project={database()} />);
    await userEvent.selectOptions(await screen.findByLabelText('Table'), 'orders');
    await userEvent.click(await screen.findByRole('button', { name: 'Drop index i_a' }));
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Drop index' }));
    expect(await confirmDialog().findByRole('alert')).toHaveTextContent('i_a backs a constraint');
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Cancel' }));
    await userEvent.click(screen.getByRole('button', { name: 'Drop index i_b' }));
    expect(confirmDialog().queryByRole('alert')).not.toBeInTheDocument();
  });
});

describe('indexes and schemas', () => {
  const idx = (table: string) => [{ name: `${table}_idx`, tableName: table, columns: ['id'], unique: false, type: 'btree' }];
  const indexCalls = () => vi.mocked(api.get).mock.calls.filter(([url]) => String(url).endsWith('/indexes'));

  test('two tables with one name in two schemas are told apart by the chosen option', async () => {
    plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'public', type: 'BASE TABLE' }, { name: 'orders', schema: 'sales', type: 'BASE TABLE' }];
    plane.routes['/schema/p1/tables/orders/indexes'] = idx('orders');
    renderTab(<IndexesView project={database()} />);
    await userEvent.selectOptions(await screen.findByLabelText('Table'), 'sales.orders');
    await screen.findByText('orders_idx');
    expect(indexCalls().at(-1)?.[1]).toEqual({ params: { schema: 'sales' } });
    await userEvent.click(screen.getByRole('button', { name: 'Drop index orders_idx' }));
    await userEvent.click(confirmDialog().getByRole('button', { name: 'Drop index' }));
    expect(api.delete).toHaveBeenCalledWith('/schema/p1/indexes/orders_idx', { params: { schema: 'sales', table: 'orders' } });
  });

  test('a MySQL project sends its database as the schema', async () => {
    const mysql = database({ databaseType: 'MYSQL', databaseName: 'shop' });
    plane.routes['/provision/p1'] = mysql;
    plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'shop', type: 'BASE TABLE' }];
    plane.routes['/schema/p1/tables/orders/indexes'] = idx('orders');
    renderTab(<IndexesView project={mysql} />);
    await userEvent.selectOptions(await screen.findByLabelText('Table'), 'orders');
    await screen.findByText('orders_idx');
    expect(indexCalls().at(-1)?.[1]).toEqual({ params: { schema: 'shop' } });
  });

  test('a MySQL project whose database name is empty and whose tables name no schema falls back to the server default', async () => {
    const mysql = database({ databaseType: 'MYSQL', databaseName: '' });
    plane.routes['/provision/p1'] = mysql;
    plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: '', type: 'BASE TABLE' }];
    plane.routes['/schema/p1/tables/orders/indexes'] = idx('orders');
    renderTab(<IndexesView project={mysql} />);
    await userEvent.selectOptions(await screen.findByLabelText('Table'), 'orders');
    await screen.findByText('orders_idx');
    expect(indexCalls().at(-1)?.[1]).toEqual({ params: { schema: 'public' } });
  });
});
