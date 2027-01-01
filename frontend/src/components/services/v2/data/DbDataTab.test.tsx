import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { DbDataTab } from './DbDataTab';
import { database, plane, renderTab, resetPlane, settle } from '../dbTabTestKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));
vi.mock('../../../schema/SchemaCanvas', () => ({ SchemaCanvas: () => <div /> }));

const COLUMNS = [
  { name: 'id', dataType: 'int4', nullable: false, primaryKey: true, unique: true, defaultValue: "nextval('orders_id_seq')", ordinalPosition: 1 },
  { name: 'item', dataType: 'text', nullable: false, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 2 },
  { name: 'amount', dataType: 'numeric', nullable: true, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 3 },
];
const ROWS = {
  columns: [{ name: 'id', dataType: 'int4' }, { name: 'item', dataType: 'text' }, { name: 'amount', dataType: 'numeric' }],
  rows: [[1, 'coffee', '3.50'], [2, 'book', '12.00'], [3, 'laptop', null]],
  totalCount: 3,
};
const DOC = { projectId: 'p1', version: 1, functions: [], functionPermissions: [], tables: [{ table: 'public.orders', role: 'user', select: { filter: {}, columns: '*' } }] };

function serve() {
  plane.routes['/provision/p1'] = database();
  plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'public', type: 'BASE TABLE', comment: null }, { name: 'customers', schema: 'public', type: 'BASE TABLE', comment: null }];
  plane.routes['/schema/p1/tables/orders/columns'] = COLUMNS;
  plane.routes['/schema/p1/tables/orders/rows'] = ROWS;
  plane.routes['/provision/p1/permissions/'] = DOC;
}

const open = (search = '?service=database&tab=data&table=orders') => renderTab(<DbDataTab project={database()} />, `/project/p1${search}`);

beforeEach(() => { resetPlane(); serve(); });

describe('data tab: the table list and the grid', () => {
  test('lists the tables and opens the one in the URL with its row count and API badges', async () => {
    open();
    expect(await screen.findByText('public · 2 tables')).toBeInTheDocument();
    expect(await screen.findByTestId('row-count')).toHaveTextContent('3 rows');
    expect(await screen.findByText('API: user can read')).toBeInTheDocument();
    expect(screen.getByText('anon: no access')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'orders' })).toHaveAttribute('aria-current', 'page');
    expect(screen.getByRole('link', { name: 'SQL editor' })).toHaveAttribute('href', expect.stringContaining('view=sql'));
    expect(screen.getByTestId('page-range')).toHaveTextContent('1–3 of 3');
    expect(screen.getByText('NULL')).toBeInTheDocument();
  });

  test('hides the API badges from someone below Developer: the document is not theirs to read', async () => {
    plane.role = 'viewer';
    open();
    await screen.findByTestId('row-count');
    await settle();
    expect(screen.queryByText('API: user can read')).not.toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/provision/p1/permissions/')).toBe(false);
  });

  test('asks for a table when none is open, and says so when there are none', async () => {
    open('?service=database&tab=data');
    expect(await screen.findByText('Select a table from the list')).toBeInTheDocument();
  });

  test('a project with no tables shows the first-call guide, not a blank panel', async () => {
    plane.routes['/schema/p1/tables'] = [];
    open('?service=database&tab=data');
    expect(await screen.findByText('No tables yet')).toBeInTheDocument();
    expect(screen.getByText('public · 0 tables')).toBeInTheDocument();
  });

  test('a table list that fails to load says why and does not look empty', async () => {
    plane.failing.add('/schema/p1/tables');
    open('?service=database&tab=data');
    expect(await screen.findByTestId('tables-load-error')).toHaveTextContent('The server said no');
    expect(screen.queryByText('No tables yet')).not.toBeInTheDocument();
  });

  test('rows that fail to load show the error with a retry, and nothing was changed', async () => {
    plane.failing.add('/schema/p1/tables/orders/rows');
    open();
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  });

  test('an empty table says so and offers Insert row', async () => {
    plane.routes['/schema/p1/tables/orders/rows'] = { ...ROWS, rows: [], totalCount: 0 };
    open();
    expect(await screen.findByTestId('rows-empty')).toHaveTextContent('No rows in orders yet');
    expect(screen.getByTestId('page-range')).toHaveTextContent('0 of 0');
    expect(screen.getByRole('button', { name: '+ Insert row' })).toBeInTheDocument();
  });
});

describe('data tab: editing rows', () => {
  test('a click on a row opens it beside the grid with the primary key fixed', async () => {
    open();
    await userEvent.click(await screen.findByTestId('grid-row-1'));
    const editor = await screen.findByRole('complementary', { name: 'Edit row' });
    expect(within(editor).getByText('Edit row 2')).toBeInTheDocument();
    expect(within(editor).getByLabelText(/^id/)).toBeDisabled();
    expect(within(editor).getByLabelText(/^item/)).toHaveValue('book');
    expect(within(editor).getByText(/primary key · set by the database/)).toBeInTheDocument();
  });

  test('Save sends only the columns that changed and the primary key as the address', async () => {
    open();
    await userEvent.click(await screen.findByTestId('grid-row-1'));
    const editor = await screen.findByRole('complementary', { name: 'Edit row' });
    await userEvent.clear(within(editor).getByLabelText(/^item/));
    await userEvent.type(within(editor).getByLabelText(/^item/), 'novel');
    await userEvent.click(within(editor).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/schema/p1/tables/orders/rows', { pk: { column: 'id', value: '2' }, data: { item: 'novel' } }));
    await waitFor(() => expect(screen.queryByRole('complementary', { name: 'Edit row' })).not.toBeInTheDocument());
  });

  test('Save with nothing changed closes without calling the server', async () => {
    open();
    await userEvent.click(await screen.findByTestId('grid-row-0'));
    await userEvent.click(within(await screen.findByRole('complementary', { name: 'Edit row' })).getByRole('button', { name: 'Save' }));
    expect(api.patch).not.toHaveBeenCalled();
    expect(screen.queryByRole('complementary', { name: 'Edit row' })).not.toBeInTheDocument();
  });

  test('Cancel closes the editor and changes nothing', async () => {
    open();
    await userEvent.click(await screen.findByTestId('grid-row-0'));
    await userEvent.click(within(await screen.findByRole('complementary', { name: 'Edit row' })).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('complementary', { name: 'Edit row' })).not.toBeInTheDocument();
    expect(api.patch).not.toHaveBeenCalled();
  });

  test('Delete row asks first, then deletes by the primary key', async () => {
    open();
    await userEvent.click(await screen.findByTestId('grid-row-1'));
    await userEvent.click(within(await screen.findByRole('complementary', { name: 'Edit row' })).getByRole('button', { name: 'Delete row' }));
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: /^Delete/ }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/schema/p1/tables/orders/rows', { data: { pk: { column: 'id', value: '2' } } }));
  });

  test('Insert row leaves out the column the database numbers and drops blanks', async () => {
    open();
    await userEvent.click(await screen.findByRole('button', { name: '+ Insert row' }));
    const editor = await screen.findByRole('complementary', { name: 'Insert row' });
    expect(within(editor).queryByLabelText(/^id/)).not.toBeInTheDocument();
    await userEvent.type(within(editor).getByLabelText(/^item/), 'pen');
    await userEvent.click(within(editor).getByRole('button', { name: 'Insert' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/schema/p1/tables/orders/rows', { data: { item: 'pen' } }));
  });
});

describe('data tab: bulk actions, sort and pages', () => {
  test('ticking a row swaps Sort for Export and Delete; select all ticks every row', async () => {
    open();
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Select row 1' }));
    expect(screen.getByText('1 selected')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Export' })).toBeInTheDocument();
    expect(screen.queryByLabelText('Sort by')).not.toBeInTheDocument();
    expect(screen.queryByRole('complementary', { name: 'Edit row' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select all rows' }));
    expect(screen.getByText('3 selected')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select all rows' }));
    expect(screen.getByLabelText('Sort by')).toBeInTheDocument();
  });

  test('bulk Delete confirms, then deletes every ticked row by its key', async () => {
    open();
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Select row 1' }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select row 3' }));
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }));
    expect(api.delete).not.toHaveBeenCalled();
    expect(await screen.findByText(/Delete 2 selected rows from orders/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Delete rows' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledTimes(2));
    expect(vi.mocked(api.delete).mock.calls.map(([, config]) => (config as { data: { pk: { value: string } } }).data.pk.value)).toEqual(['1', '3']);
  });

  test('choosing a sort column asks the server for that order', async () => {
    open();
    await screen.findByRole('option', { name: 'amount' });
    await userEvent.selectOptions(screen.getByLabelText('Sort by'), 'amount');
    await userEvent.selectOptions(screen.getByLabelText('Sort direction'), 'desc');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/schema/p1/tables/orders/rows', { params: expect.objectContaining({ sort: 'amount', order: 'desc', offset: 0 }) }));
  });

  test('the next page asks for the next offset; the first page has no previous', async () => {
    plane.routes['/schema/p1/tables/orders/rows'] = { ...ROWS, totalCount: 120 };
    open();
    expect(await screen.findByRole('button', { name: 'Previous page' })).toBeDisabled();
    await userEvent.click(screen.getByRole('button', { name: 'Next page' }));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/schema/p1/tables/orders/rows', { params: expect.objectContaining({ limit: 50, offset: 50 }) }));
    expect(await screen.findByTestId('page-range')).toHaveTextContent('51–100 of 120');
  });
});

describe('data tab: the other views', () => {
  test('API access lists each table and role as boxes, and saves only what was ticked', async () => {
    open('?service=database&tab=data&view=api');
    const box = await screen.findByRole('checkbox', { name: 'orders anon read' });
    expect(box).not.toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'orders user read' })).toBeChecked();
    const save = screen.getByRole('button', { name: 'Save rules' });
    expect(save).toBeDisabled();
    await userEvent.click(box);
    await userEvent.click(save);
    await userEvent.click(await screen.findByRole('button', { name: 'Allow all rows' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/provision/p1/permissions/tables/public.orders/roles/anon/select', { filter: {}, columns: '*' }));
    expect(api.put).toHaveBeenCalledTimes(1);
    expect(api.delete).not.toHaveBeenCalled();
  });

  test('API access unticks a rule by deleting it', async () => {
    open('?service=database&tab=data&view=api');
    await userEvent.click(await screen.findByRole('checkbox', { name: 'orders user read' }));
    await userEvent.click(screen.getByRole('button', { name: 'Save rules' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/provision/p1/permissions/tables/public.orders/roles/user/select'));
  });

  test('API access is for Developers: a Viewer is told so and the document is not read', async () => {
    plane.role = 'viewer';
    open('?service=database&tab=data&view=api');
    expect(await screen.findByText(/project developers and above/)).toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/provision/p1/permissions/')).toBe(false);
  });

  test('View as file shows the rules', async () => {
    open('?service=database&tab=data&view=api');
    await userEvent.click(await screen.findByRole('button', { name: 'View as file' }));
    expect(await screen.findByTestId('rules-file')).toHaveTextContent('public.orders');
  });

  test('SQL editor and Schema open in place of the grid', async () => {
    open('?service=database&tab=data&view=sql');
    expect(await screen.findByText('API access rules do not apply')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'SQL editor' })).toHaveAttribute('aria-current', 'page');
    expect(screen.queryByTestId('row-grid')).not.toBeInTheDocument();
  });

  test('Schema shows the diagram of the tables', async () => {
    plane.routes['/schema/p1/relationships'] = [];
    open('?service=database&tab=data&view=schema');
    expect(await screen.findByText('Schema')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Schema' })).toHaveAttribute('aria-current', 'page');
  });
});

describe('data tab on a phone: what was picked is brought on screen', () => {
  const scrolled: Element[] = [];
  const phone = (matches: boolean) => vi.spyOn(globalThis, 'matchMedia').mockImplementation(((query: string) => ({ matches, media: query, addEventListener: () => {}, removeEventListener: () => {} })) as never);
  beforeEach(() => {
    scrolled.length = 0;
    Element.prototype.scrollIntoView = function scrollIntoView(this: Element) { scrolled.push(this); };
  });
  afterEach(() => vi.restoreAllMocks());

  test('picking a table scrolls to it, and picking it again scrolls back to it', async () => {
    phone(true);
    open('?service=database&tab=data');
    await screen.findByText('Select a table from the list');
    await settle();
    expect(scrolled).toHaveLength(0);
    await userEvent.click(screen.getByRole('link', { name: 'orders' }));
    await waitFor(() => expect(scrolled).toEqual([screen.getByTestId('data-view')]));
    await userEvent.click(screen.getByRole('link', { name: 'orders' }));
    await waitFor(() => expect(scrolled).toHaveLength(2));
  });

  test('picking the SQL editor scrolls to it', async () => {
    phone(true);
    open('?service=database&tab=data');
    await screen.findByText('Select a table from the list');
    await userEvent.click(screen.getByRole('link', { name: 'SQL editor' }));
    await waitFor(() => expect(scrolled).toContain(screen.getByTestId('data-view')));
  });

  test('a wide window does not scroll', async () => {
    phone(false);
    open();
    await screen.findByTestId('row-count');
    await userEvent.click(screen.getByRole('link', { name: 'customers' }));
    await settle();
    expect(scrolled).toHaveLength(0);
  });
});

describe('data tab: a table whose row policies hide its rows (EXC-1334)', () => {
  const SQL = 'CREATE POLICY studio_and_api_read ON "public"."orders" FOR SELECT TO "the_login" USING (true);';

  const openHidden = async (rowPolicy: { login: string; sql?: string }) => {
    plane.routes['/schema/p1/tables/orders/rows'] = { ...ROWS, rows: [], totalCount: 0, rowPolicy };
    open();
    return screen.findByTestId('rows-hidden');
  };

  test('a table with no policy gets the SQL, and is told the app login will read every row', async () => {
    const note = await openHidden({ login: 'the_login', sql: SQL });
    expect(note).toHaveTextContent('has no policy');
    expect(note).toHaveTextContent('over your own connection');
    expect(note).toHaveTextContent('the app login (the_login), which Studio and the APIs use, will read every row');
    expect(within(note).getByText(SQL)).toBeInTheDocument();
    expect(within(note).getByRole('button', { name: 'Copy SQL' })).toBeInTheDocument();
    expect(screen.queryByText('No rows in orders yet')).not.toBeInTheDocument();
  });

  test('a table with policies of its own is offered no SQL', async () => {
    const note = await openHidden({ login: 'the_login' });
    expect(note).toHaveTextContent('You have row policies on it, or on the table it is a partition of, so no SQL is offered here');
    expect(note).toHaveTextContent('the_login');
    expect(note).not.toHaveTextContent('CREATE POLICY');
    expect(within(note).queryByRole('button', { name: 'Copy SQL' })).not.toBeInTheDocument();
  });

  test('an empty table without that says it has no rows yet', async () => {
    plane.routes['/schema/p1/tables/orders/rows'] = { ...ROWS, rows: [], totalCount: 0 };
    open();
    expect(await screen.findByText('No rows in orders yet')).toBeInTheDocument();
    expect(screen.queryByTestId('rows-hidden')).not.toBeInTheDocument();
  });
});
