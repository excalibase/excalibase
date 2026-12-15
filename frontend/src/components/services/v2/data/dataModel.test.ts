import { describe, expect, it } from 'vitest';
import type { ColumnInfo } from '../../../../types/schema';
import { csvOf, dataSearch, pageRange, parseDataState, rowPatch, rowRecord, showCell } from './dataModel';

const col = (name: string, extra: Partial<ColumnInfo> = {}): ColumnInfo =>
  ({ name, dataType: 'text', nullable: true, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 1, comment: null, characterMaximumLength: null, numericPrecision: null, numericScale: null, ...extra });

describe('parseDataState', () => {
  it('opens the table list when nothing is asked', () => {
    expect(parseDataState(new URLSearchParams(''))).toEqual({ view: 'table', table: '' });
  });
  it('reads a table, and a view that has no table', () => {
    expect(parseDataState(new URLSearchParams('table=orders'))).toEqual({ view: 'table', table: 'orders' });
    expect(parseDataState(new URLSearchParams('view=sql&table=orders'))).toEqual({ view: 'sql', table: '' });
  });
  it('falls back to the table view for a view it does not know', () => {
    expect(parseDataState(new URLSearchParams('view=drop'))).toEqual({ view: 'table', table: '' });
  });
});

describe('dataSearch', () => {
  it('keeps the panel parameters and sets the view and table', () => {
    const next = dataSearch(new URLSearchParams('service=database&tab=data&view=sql'), { view: 'table', table: 'orders' });
    expect(next.toString()).toBe('service=database&tab=data&table=orders');
  });
  it('drops the table for a view that has none', () => {
    const next = dataSearch(new URLSearchParams('service=database&tab=data&table=orders'), { view: 'sql', table: '' });
    expect(next.toString()).toBe('service=database&tab=data&view=sql');
  });
  it('keeps the table for API access, which can show one table', () => {
    const next = dataSearch(new URLSearchParams('service=database&tab=data'), { view: 'api', table: 'orders' });
    expect(next.toString()).toBe('service=database&tab=data&view=api&table=orders');
    expect(parseDataState(next)).toEqual({ view: 'api', table: 'orders' });
  });
});

describe('pageRange', () => {
  it('says 1–3 of 3', () => expect(pageRange(0, 50, 3)).toBe('1–3 of 3'));
  it('says the second page', () => expect(pageRange(1, 50, 120)).toBe('51–100 of 120'));
  it('stops at the total on the last page', () => expect(pageRange(2, 50, 120)).toBe('101–120 of 120'));
  it('says 0 of 0 for an empty table', () => expect(pageRange(0, 50, 0)).toBe('0 of 0'));
});

describe('rowRecord and showCell', () => {
  it('pairs columns with their values; a missing value is empty', () => {
    expect(rowRecord([{ name: 'id', dataType: 'int4' }, { name: 'item', dataType: 'text' }, { name: 'n', dataType: 'text' }], [2, 'book', null])).toEqual({ id: '2', item: 'book', n: '' });
  });
  it('shows NULL for a missing value and JSON for an object', () => {
    expect(showCell(null)).toBe('NULL');
    expect(showCell({ a: 1 })).toBe('{"a":1}');
    expect(showCell(false)).toBe('false');
  });
});

describe('rowPatch', () => {
  const columns = [col('id', { primaryKey: true, dataType: 'int4', nullable: false }), col('item', { nullable: false }), col('note'), col('amount', { dataType: 'numeric' })];
  const original = { id: '2', item: 'book', note: '', amount: '12.00' };

  it('sends only what changed', () => {
    expect(rowPatch(columns, original, { ...original, item: 'novel' })).toEqual({ item: 'novel' });
  });
  it('never sends the primary key', () => {
    expect(rowPatch(columns, original, { ...original, id: '9' })).toEqual({});
  });
  it('turns an emptied number into NULL when the column allows it', () => {
    expect(rowPatch(columns, original, { ...original, amount: '' })).toEqual({ amount: null });
  });
  it('keeps an emptied text as an empty string', () => {
    expect(rowPatch(columns, { ...original, note: 'x' }, { ...original, note: '' })).toEqual({ note: '' });
  });
  it('leaves a NULL alone when it is still empty', () => {
    expect(rowPatch(columns, original, { ...original, note: '' })).toEqual({});
  });
});

describe('csvOf', () => {
  it('writes a header and the chosen rows, with formulas defused', () => {
    const csv = csvOf([{ name: 'id', dataType: 'int4' }, { name: 'item', dataType: 'text' }], [[1, '=SUM(A1)'], [2, 'book']]);
    expect(csv).toBe('id,item\n"1","\'=SUM(A1)"\n"2","book"');
  });
});
