import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { focusManager } from '@tanstack/react-query';
import { api } from '../../../../api/client';
import { DbDataTab } from './DbDataTab';
import { database, plane, renderTab, resetPlane } from '../dbTabTestKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));
vi.mock('../../../schema/SchemaCanvas', () => ({ SchemaCanvas: () => <div /> }));

const col = (name: string, extra = {}) => ({ name, dataType: 'text', nullable: true, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 1, ...extra });
const COLUMNS = [col('id', { dataType: 'int4', primaryKey: true, nullable: false }), col('item', { nullable: false }), col('amount', { dataType: 'numeric' })];
const META = [{ name: 'id', dataType: 'int4' }, { name: 'item', dataType: 'text' }, { name: 'amount', dataType: 'numeric' }];
const ROWS = { columns: META, rows: [[1, 'coffee', '3.50'], [2, 'book', '12.00'], [3, 'laptop', '899.99']], totalCount: 3 };
const REORDERED = { columns: META, rows: [[3, 'laptop', '899.99'], [1, 'coffee', '3.50'], [2, 'book', '12.00']], totalCount: 3 };
const DOC = (table: string) => ({ projectId: 'p1', version: 1, functions: [], functionPermissions: [], tables: [{ table, role: 'user', select: { filter: {}, columns: '*' } }] });

function serve(columns: unknown = COLUMNS, project = database(), schema = 'public') {
  plane.routes['/provision/p1'] = project;
  plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema, type: 'BASE TABLE', comment: null }];
  plane.routes['/schema/p1/tables/orders/columns'] = columns;
  plane.routes['/schema/p1/tables/orders/rows'] = ROWS;
  plane.routes['/provision/p1/permissions/'] = DOC(`${schema}.orders`);
  return project;
}
const open = (project = database(), search = '?service=database&tab=data&table=orders') => renderTab(<DbDataTab project={project} />, `/project/p1${search}`);
const refetch = async (rows: unknown) => {
  plane.routes['/schema/p1/tables/orders/rows'] = rows;
  // The window coming back into focus refetches every stale query, as it does for a person.
  await act(async () => { focusManager.setFocused(false); focusManager.setFocused(true); });
};

beforeEach(() => { resetPlane(); serve(); });

describe('row editor: the row opened is the row saved', () => {
  test('a refetch that reorders the rows while editing still patches the opened row, and only what changed', async () => {
    open();
    await userEvent.click(await screen.findByTestId('grid-row-1'));
    const editor = await screen.findByRole('complementary', { name: 'Edit row' });
    await userEvent.type(within(editor).getByLabelText(/^item/), 's');
    await refetch(REORDERED);
    await waitFor(() => expect(screen.getByTestId('grid-row-1')).toHaveTextContent('coffee'));
    await userEvent.click(within(editor).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalledTimes(1));
    expect(api.patch).toHaveBeenCalledWith('/schema/p1/tables/orders/rows', { pk: { column: 'id', value: '2' }, data: { item: 'books' } });
  });
});

describe('bulk delete', () => {
  test('ticked rows are kept by key: a refetch that reorders them deletes the rows that were ticked', async () => {
    open();
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Select row 1' }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select row 3' }));
    await refetch(REORDERED);
    await waitFor(() => expect(screen.getByTestId('grid-row-0')).toHaveTextContent('laptop'));
    expect(screen.getByRole('checkbox', { name: 'Select row 1' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'Select row 2' })).toBeChecked();
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Delete rows' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledTimes(2));
    expect(vi.mocked(api.delete).mock.calls.map(([, c]) => (c as { data: { pk: { value: string } } }).data.pk.value).sort()).toEqual(['1', '3']);
  });

  test('a failure stops, says N of M deleted with the error, and keeps the rest ticked', async () => {
    open();
    vi.mocked(api.delete).mockResolvedValueOnce({ data: {} } as never).mockRejectedValue(Object.assign(new Error('x'), { response: { status: 409, data: { error: 'row is referenced' } } }));
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Select all rows' }));
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Delete rows' }));
    const alert = await screen.findByTestId('bulk-delete-error');
    expect(alert).toHaveTextContent('1 of 3 deleted');
    expect(alert).toHaveTextContent('row is referenced');
    expect(api.delete).toHaveBeenCalledTimes(2);
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('a table with no primary key refuses a bulk delete', async () => {
    serve(COLUMNS.map((c) => ({ ...c, primaryKey: false })));
    open();
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Select row 1' }));
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }));
    expect(await screen.findByTestId('bulk-delete-error')).toHaveTextContent('no primary key');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(api.delete).not.toHaveBeenCalled();
  });
});

describe('a MySQL-shaped project: the schema is the database name', () => {
  const mysql = database({ databaseType: 'MYSQL', databaseName: 'app' });
  beforeEach(() => serve(COLUMNS, mysql, 'app'));

  test('the API badges read the rules saved under app.orders', async () => {
    open(mysql);
    expect(await screen.findByText('API: user can read')).toBeInTheDocument();
  });

  test('API access shows the existing rule ticked and saves a new one under app.orders', async () => {
    open(mysql, '?service=database&tab=data&view=api');
    expect(await screen.findByRole('checkbox', { name: 'orders user read' })).toBeChecked();
    await userEvent.click(screen.getByRole('checkbox', { name: 'orders anon read' }));
    await userEvent.click(screen.getByRole('button', { name: 'Save rules' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Allow all rows' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/provision/p1/permissions/tables/app.orders/roles/anon/select', { filter: {}, columns: '*' }));
  });
});

describe('API access: per-operation rules', () => {
  const doc = {
    projectId: 'p1', version: 1, functions: [], functionPermissions: [],
    tables: [{ table: 'public.orders', role: 'user', select: { filter: { id: { _eq: 'X-Excalibase-User-Id' } }, columns: '*' }, update: { filter: {}, check: {}, columns: ['item'] } }],
  };
  beforeEach(() => { plane.routes['/provision/p1/permissions/'] = doc; });

  test('each rule that exists has its own editor, for read and for update', async () => {
    open(database(), '?service=database&tab=data&view=api');
    expect(await screen.findByRole('button', { name: 'Edit read rule of user on orders' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Edit insert rule of user on orders' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Edit update rule of user on orders' }));
    const panel = await screen.findByTestId('sidepanel');
    expect(panel).toHaveTextContent(/update/i);
  });

  test('the footer does not say the file can be edited', async () => {
    open(database(), '?service=database&tab=data&view=api');
    await screen.findByRole('button', { name: 'Save rules' });
    expect(screen.queryByText(/full rules file are under View as file/)).not.toBeInTheDocument();
    expect(screen.getByText(/last column/)).toBeInTheDocument();
  });

  test('opening one table from its old permissions URL shows only that table, with a way back', async () => {
    plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'public' }, { name: 'customers', schema: 'public' }];
    open(database(), '?service=database&tab=data&view=api&table=orders');
    await screen.findByRole('checkbox', { name: 'orders user read' });
    expect(screen.queryByRole('checkbox', { name: 'customers user read' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('link', { name: 'Show every table' }));
    expect(await screen.findByRole('checkbox', { name: 'customers user read' })).toBeInTheDocument();
  });
});

describe('SQL view: click a table to start a query', () => {
  test('choosing a table puts a SELECT for it in the editor', async () => {
    open(database(), '?service=database&tab=data&view=sql');
    await userEvent.selectOptions(await screen.findByLabelText('Start a query from a table'), 'orders');
    await userEvent.click(screen.getByTestId('run-query-btn'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/schema/p1/query', { query: 'SELECT * FROM "orders" LIMIT 100;' }));
  });
});
