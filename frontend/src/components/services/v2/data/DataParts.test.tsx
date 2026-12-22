import { describe, expect, test, vi } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { RowGrid } from './RowGrid';
import { RowEditor } from './RowEditor';
import { TableToolbar } from './TableToolbar';
import { TableFooter } from './TableFooter';
import { ColumnsPanel } from './ColumnsPanel';
import type { ColumnInfo } from '../../../../types/schema';

const COLUMNS = [{ name: 'id', dataType: 'int4' }, { name: 'item', dataType: 'text' }];
const col = (name: string, extra: Partial<ColumnInfo> = {}): ColumnInfo =>
  ({ name, dataType: 'text', nullable: true, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 1, comment: null, characterMaximumLength: null, numericPrecision: null, numericScale: null, ...extra });

describe('RowGrid', () => {
  const setup = (selected: number[] = [], editing: number | null = null) => {
    const handlers = { onOpen: vi.fn(), onToggle: vi.fn(), onToggleAll: vi.fn() };
    render(<RowGrid columns={COLUMNS} rows={[[1, 'coffee'], [2, null]]} selected={new Set(selected)} editing={editing} {...handlers} />);
    return handlers;
  };

  test('shows column names with types, values, and NULL for a missing value', () => {
    setup();
    expect(screen.getByRole('columnheader', { name: 'item text' })).toBeInTheDocument();
    expect(screen.getByText('coffee')).toBeInTheDocument();
    expect(screen.getByText('NULL')).toBeInTheDocument();
  });

  test('a click on a row opens it, and the tick does not', async () => {
    const { onOpen, onToggle } = setup();
    await userEvent.click(screen.getByText('coffee'));
    expect(onOpen).toHaveBeenCalledWith(0);
    onOpen.mockClear();
    await userEvent.click(screen.getByRole('checkbox', { name: 'Select row 2' }));
    expect(onToggle).toHaveBeenCalledWith(1);
    expect(onOpen).not.toHaveBeenCalled();
  });

  test('select all is ticked only when every row is', () => {
    setup([0, 1]);
    expect(screen.getByRole('checkbox', { name: 'Select all rows' })).toBeChecked();
  });

  test('select all is not ticked for part of the rows', () => {
    setup([0]);
    expect(screen.getByRole('checkbox', { name: 'Select all rows' })).not.toBeChecked();
  });

  test('the row being edited is marked', () => {
    setup([], 1);
    expect(screen.getByTestId('grid-row-1')).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByTestId('grid-row-0')).toHaveAttribute('aria-selected', 'false');
  });
});

describe('RowEditor', () => {
  const columns = [col('id', { dataType: 'int4', primaryKey: true, nullable: false, defaultValue: "nextval('s')" }), col('item', { nullable: false }), col('at', { dataType: 'timestamptz', defaultValue: 'now()' })];

  test('an edit shows the key fixed and what each column needs', () => {
    render(<RowEditor mode="edit" title="Edit row 2" columns={columns} initial={{ id: '2', item: 'book', at: '' }} saving={false} onSave={vi.fn()} onDelete={vi.fn()} onClose={vi.fn()} />);
    expect(screen.getByLabelText(/^id/)).toBeDisabled();
    expect(screen.getByText('int4 · primary key · set by the database')).toBeInTheDocument();
    expect(screen.getByText('text · required')).toBeInTheDocument();
    expect(screen.getByText('timestamptz · default now()')).toBeInTheDocument();
  });

  test('Save hands over what was typed; Cancel and the close button close', async () => {
    const onSave = vi.fn();
    const onClose = vi.fn();
    render(<RowEditor mode="edit" title="Edit row 2" columns={columns} initial={{ id: '2', item: 'book', at: '' }} saving={false} onSave={onSave} onClose={onClose} />);
    await userEvent.type(screen.getByLabelText(/^item/), 's');
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(onSave).toHaveBeenCalledWith({ id: '2', item: 'books', at: '' });
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    await userEvent.click(screen.getByRole('button', { name: 'Close row editor' }));
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  test('an insert has no Delete and no database-numbered key, and Save is disabled while saving', () => {
    render(<RowEditor mode="insert" title="Insert row" columns={columns} initial={{}} saving onSave={vi.fn()} onDelete={vi.fn()} onClose={vi.fn()} />);
    expect(screen.queryByLabelText(/^id/)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete row' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Insert' })).toBeDisabled();
  });

  test('Delete row asks the page, it does not delete', async () => {
    const onDelete = vi.fn();
    render(<RowEditor mode="edit" title="Edit row 2" columns={columns} initial={{ id: '2' }} saving={false} onSave={vi.fn()} onDelete={onDelete} onClose={vi.fn()} />);
    await userEvent.click(screen.getByRole('button', { name: 'Delete row' }));
    expect(onDelete).toHaveBeenCalledTimes(1);
  });
});

describe('RowEditor read-only', () => {
  test('shows the values, cannot change them, and has no Save or Delete row', () => {
    const columns = [col('id', { primaryKey: true, dataType: 'int4' })];
    render(<RowEditor mode="edit" title="Edit row 2" columns={columns} initial={{ id: '2' }} saving={false} readOnly onSave={vi.fn()} onDelete={vi.fn()} onClose={vi.fn()} />);
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete row' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Close' })).toBeInTheDocument();
  });
});

describe('TableToolbar', () => {
  const base = { table: 'orders', total: 1, badges: [], columns: COLUMNS, sort: null, selected: 0, refreshing: false, onSort: vi.fn(), onRefresh: vi.fn(), onColumns: vi.fn(), onInsert: vi.fn(), onExport: vi.fn(), onDelete: vi.fn(), canWrite: true, writeReason: null };

  test('without write rights Insert and Delete are off and carry the reason', () => {
    const { rerender } = render(<TableToolbar {...base} canWrite={false} writeReason="Viewers cannot." />);
    expect(screen.getByRole('button', { name: '+ Insert row' })).toBeDisabled();
    expect(screen.getByRole('button', { name: '+ Insert row' })).toHaveAttribute('title', 'Viewers cannot.');
    rerender(<TableToolbar {...base} selected={2} canWrite={false} writeReason="Viewers cannot." />);
    expect(screen.getByRole('button', { name: 'Delete' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Export' })).toBeEnabled();
  });

  test('says 1 row, and picks a sort column', async () => {
    const onSort = vi.fn();
    render(<TableToolbar {...base} onSort={onSort} />);
    expect(screen.getByTestId('row-count')).toHaveTextContent('1 row');
    expect(screen.getByLabelText('Sort direction')).toBeDisabled();
    await userEvent.selectOptions(screen.getByLabelText('Sort by'), 'item');
    expect(onSort).toHaveBeenCalledWith({ col: 'item', order: 'asc' });
  });

  test('a chosen sort can change direction and be cleared', async () => {
    const onSort = vi.fn();
    render(<TableToolbar {...base} sort={{ col: 'item', order: 'asc' }} onSort={onSort} />);
    await userEvent.selectOptions(screen.getByLabelText('Sort direction'), 'desc');
    expect(onSort).toHaveBeenCalledWith({ col: 'item', order: 'desc' });
    await userEvent.selectOptions(screen.getByLabelText('Sort by'), 'No sort');
    expect(onSort).toHaveBeenLastCalledWith(null);
  });

  test('ticked rows replace Sort with Export and Delete', () => {
    render(<TableToolbar {...base} selected={2} />);
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Export' })).toBeInTheDocument();
    expect(screen.queryByLabelText('Sort by')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: '+ Insert row' })).toBeInTheDocument();
  });

  test('the API badges are shown with their tone', () => {
    render(<TableToolbar {...base} badges={[{ label: 'anon: no access', tone: 'warn', title: 't' }]} />);
    expect(screen.getByText('anon: no access')).toHaveClass('text-warn-text');
  });
});

describe('TableFooter', () => {
  test('previous is off on the first page and next on the last', () => {
    const { rerender } = render(<TableFooter page={0} size={50} total={120} onPage={vi.fn()} onSize={vi.fn()} />);
    expect(screen.getByRole('button', { name: 'Previous page' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Next page' })).toBeEnabled();
    rerender(<TableFooter page={2} size={50} total={120} onPage={vi.fn()} onSize={vi.fn()} />);
    expect(screen.getByRole('button', { name: 'Next page' })).toBeDisabled();
    expect(screen.getByTestId('page-range')).toHaveTextContent('101–120 of 120');
  });

  test('a page size choice is reported', async () => {
    const onSize = vi.fn();
    render(<TableFooter page={0} size={50} total={120} onPage={vi.fn()} onSize={onSize} />);
    await userEvent.selectOptions(screen.getByLabelText('Rows per page'), '100');
    expect(onSize).toHaveBeenCalledWith(100);
  });
});

describe('ColumnsPanel', () => {
  const setup = (extra = {}) => {
    const props = { open: true, table: 'orders', columns: [col('id', { primaryKey: true, dataType: 'int4' })], mysql: false, adding: false, onAdd: vi.fn(), onDropColumn: vi.fn(), onDropTable: vi.fn(), onClose: vi.fn(), canWrite: true, writeReason: null, ...extra };
    render(<ColumnsPanel {...props} />);
    return props;
  };

  test('lists the columns and hands over a new one', async () => {
    const { onAdd } = setup();
    expect(screen.getByTestId('column-row-id')).toBeInTheDocument();
    const add = screen.getByRole('button', { name: 'Add column' });
    expect(add).toBeDisabled();
    await userEvent.type(screen.getByLabelText(/^Column name/), 'note');
    await userEvent.click(add);
    expect(onAdd).toHaveBeenCalledWith({ name: 'note', type: 'text', nullable: true });
  });

  test('dropping a column or the table is asked of the page, not done here', async () => {
    const { onDropColumn, onDropTable } = setup();
    await userEvent.click(within(screen.getByTestId('column-row-id')).getByRole('button', { name: 'Drop column id' }));
    expect(onDropColumn).toHaveBeenCalledWith('id');
    await userEvent.click(screen.getByRole('button', { name: 'Drop table' }));
    expect(onDropTable).toHaveBeenCalledTimes(1);
  });

  test('without write rights the columns are listed and nothing can be added or dropped', () => {
    setup({ canWrite: false, writeReason: 'Read only.' });
    expect(screen.getByTestId('column-row-id')).toBeInTheDocument();
    expect(screen.getByText('Read only.')).toBeInTheDocument();
    for (const name of ['Add column', 'Drop table', 'Drop column id']) expect(screen.queryByRole('button', { name })).not.toBeInTheDocument();
  });

  test('stays closed when not open', () => {
    setup({ open: false });
    expect(screen.queryByTestId('column-row-id')).not.toBeInTheDocument();
  });
});
