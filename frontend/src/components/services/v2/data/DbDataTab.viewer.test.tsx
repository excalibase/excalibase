import { describe, test, expect, vi, beforeEach } from 'vitest';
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
];
const ROWS = {
  columns: [{ name: 'id', dataType: 'int4' }, { name: 'item', dataType: 'text' }],
  rows: [[1, 'coffee'], [2, 'book']],
  totalCount: 2,
};
const VIEWER_NOTE = 'You are a Viewer on this project. Changing data needs the Developer role or above.';

function serve() {
  plane.routes['/provision/p1'] = database();
  plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'public', type: 'BASE TABLE', comment: null }];
  plane.routes['/schema/p1/tables/orders/columns'] = COLUMNS;
  plane.routes['/schema/p1/tables/orders/rows'] = ROWS;
  plane.routes['/provision/p1/permissions/'] = { projectId: 'p1', version: 1, functions: [], functionPermissions: [], tables: [] };
}

// Waits for the table and for the role to answer, so every "off" below is read from a loaded page.
async function openTable() {
  renderTab(<DbDataTab project={database()} />, '/project/p1?service=database&tab=data&table=orders');
  await screen.findByTestId('row-count');
  await screen.findByTestId('grid-row-1');
}

beforeEach(() => { resetPlane(); serve(); });

describe('data tab: a Viewer', () => {
  beforeEach(() => { plane.role = 'viewer'; });

  test('cannot insert: the button is off and says why', async () => {
    await openTable();
    expect(await screen.findByTestId('write-reason')).toHaveTextContent(VIEWER_NOTE);
    const insert = screen.getByRole('button', { name: '+ Insert row' });
    expect(insert).toBeDisabled();
    expect(insert).toHaveAttribute('title', VIEWER_NOTE);
    await userEvent.click(insert);
    expect(screen.queryByRole('complementary', { name: 'Insert row' })).not.toBeInTheDocument();
  });

  test('opening a row shows it read-only: no Save, no Delete row', async () => {
    await openTable();
    await screen.findByTestId('write-reason');
    await userEvent.click(screen.getByTestId('grid-row-1'));
    const editor = await screen.findByRole('complementary', { name: 'Edit row' });
    expect(within(editor).getByLabelText(/^item/)).toHaveAttribute('readonly');
    expect(within(editor).getByLabelText(/^item/)).toHaveValue('book');
    expect(within(editor).queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
    expect(within(editor).queryByRole('button', { name: 'Delete row' })).not.toBeInTheDocument();
    expect(within(editor).getByRole('button', { name: 'Close' })).toBeInTheDocument();
  });

  test('sees no Add column, Drop column or Drop table', async () => {
    await openTable();
    await screen.findByTestId('write-reason');
    await userEvent.click(screen.getByTestId('columns-btn'));
    const panel = await screen.findByTestId('sidepanel');
    expect(within(panel).getByText('id')).toBeInTheDocument();
    expect(within(panel).queryByTestId('add-column-submit')).not.toBeInTheDocument();
    expect(within(panel).queryByTestId('drop-table-btn')).not.toBeInTheDocument();
    expect(within(panel).queryByRole('button', { name: /Drop column/ })).not.toBeInTheDocument();
    expect(within(panel).getByTestId('columns-write-reason')).toHaveTextContent(VIEWER_NOTE);
  });

  test('cannot start a new table or an import', async () => {
    await openTable();
    await screen.findByTestId('write-reason');
    expect(screen.getByTestId('new-table-btn')).toBeDisabled();
    expect(screen.getByTestId('new-table-btn')).toHaveAttribute('title', VIEWER_NOTE);
    expect(screen.getByTestId('import-table-btn')).toBeDisabled();
    expect(screen.getByTestId('sidebar-write-reason')).toHaveTextContent(VIEWER_NOTE);
  });

  test('can still export ticked rows but not delete them', async () => {
    await openTable();
    await screen.findByTestId('write-reason');
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select row 1' }));
    expect(screen.getByRole('button', { name: 'Export' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Delete' })).toBeDisabled();
  });
});

describe('data tab: a Developer', () => {
  beforeEach(() => { plane.role = 'developer'; });

  test('can insert: the button is on, there is no note, and Insert reaches the API', async () => {
    await openTable();
    const insert = screen.getByRole('button', { name: '+ Insert row' });
    await waitFor(() => expect(insert).toBeEnabled());
    expect(screen.queryByTestId('write-reason')).not.toBeInTheDocument();
    await userEvent.click(insert);
    const editor = await screen.findByRole('complementary', { name: 'Insert row' });
    await userEvent.type(within(editor).getByLabelText(/^item/), 'tea');
    await userEvent.click(within(editor).getByRole('button', { name: 'Insert' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/schema/p1/tables/orders/rows', { data: { item: 'tea' } }));
  });

  test('opening a row can save and delete it', async () => {
    await openTable();
    await waitFor(() => expect(screen.getByRole('button', { name: '+ Insert row' })).toBeEnabled());
    await userEvent.click(screen.getByTestId('grid-row-1'));
    const editor = await screen.findByRole('complementary', { name: 'Edit row' });
    expect(within(editor).getByLabelText(/^item/)).not.toHaveAttribute('readonly');
    expect(within(editor).getByRole('button', { name: 'Save' })).toBeInTheDocument();
    expect(within(editor).getByRole('button', { name: 'Delete row' })).toBeInTheDocument();
  });

  test('sees Add column and Drop table, and can start a table or an import', async () => {
    await openTable();
    await waitFor(() => expect(screen.getByTestId('new-table-btn')).toBeEnabled());
    expect(screen.getByTestId('import-table-btn')).toBeEnabled();
    expect(screen.queryByTestId('sidebar-write-reason')).not.toBeInTheDocument();
    await userEvent.click(screen.getByTestId('columns-btn'));
    const panel = await screen.findByTestId('sidepanel');
    expect(within(panel).getByTestId('add-column-submit')).toBeInTheDocument();
    expect(within(panel).getByTestId('drop-table-btn')).toBeInTheDocument();
    expect(within(panel).getByRole('button', { name: 'Drop column item' })).toBeInTheDocument();
    expect(within(panel).queryByTestId('columns-write-reason')).not.toBeInTheDocument();
  });
});

describe('data tab: while the role is not known', () => {
  test('writes stay off with no message while it loads', async () => {
    const waiting = (url: string): Promise<unknown> => {
      if (url === '/orgs') return new Promise(() => undefined);
      if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } });
      if (url in plane.routes) return Promise.resolve({ data: plane.routes[url] });
      return Promise.reject(new Error('not mocked'));
    };
    vi.mocked(api.get).mockImplementation(waiting as never);
    await openTable();
    await settle();
    expect(screen.getByRole('button', { name: '+ Insert row' })).toBeDisabled();
    expect(screen.queryByTestId('write-reason')).not.toBeInTheDocument();
  });

  test('a role that could not be read keeps writes off and says to reload', async () => {
    plane.failing.add('/orgs');
    await openTable();
    expect(await screen.findByTestId('write-reason')).toHaveTextContent("We couldn't load your role on this project, so changing data is turned off. Reload the page to try again.");
    expect(screen.getByRole('button', { name: '+ Insert row' })).toBeDisabled();
  });
});
