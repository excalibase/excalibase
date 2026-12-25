import { describe, test, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { AppDatabasesPicker } from './AppDatabasesPicker';
import { emptyEnvRow, type EnvRow } from './appFormModel';

const reference = (name: string, source?: string): EnvRow => ({ ...emptyEnvRow(), name, kind: 'reference', source });

function renderPicker(rows: EnvRow[], onChange = vi.fn()) {
  render(<AppDatabasesPicker databases={['shop', 'ledger']} firstDatabase="shop" rows={rows} onChange={onChange} />);
  return onChange;
}

describe('AppDatabasesPicker', () => {
  test('lists every database by name and ticks those the app reads', () => {
    renderPicker([reference('LEDGER_URL', 'ledger')]);
    expect(screen.getByLabelText('shop')).not.toBeChecked();
    expect(screen.getByLabelText('ledger')).toBeChecked();
  });

  test('a reference with no database of its own counts for the first database', () => {
    renderPicker([reference('DATABASE_URL')]);
    expect(screen.getByLabelText('shop')).toBeChecked();
  });

  test('ticking a database adds a reference to it by name', () => {
    const onChange = renderPicker([]);
    fireEvent.click(screen.getByLabelText('ledger'));
    const rows = onChange.mock.calls[0][0] as EnvRow[];
    expect(rows).toHaveLength(1);
    expect(rows[0]).toMatchObject({ name: 'LEDGER_DATABASE_URL', kind: 'reference', variable: 'DATABASE_URL', source: 'ledger' });
  });

  test('the first database gets the plain DATABASE_URL', () => {
    const onChange = renderPicker([]);
    fireEvent.click(screen.getByLabelText('shop'));
    expect((onChange.mock.calls[0][0] as EnvRow[])[0].name).toBe('DATABASE_URL');
  });

  test('a name already taken by another variable is not reused', () => {
    const taken = { ...emptyEnvRow(), name: 'LEDGER_DATABASE_URL', kind: 'literal' as const };
    const onChange = renderPicker([taken]);
    fireEvent.click(screen.getByLabelText('ledger'));
    const rows = onChange.mock.calls[0][0] as EnvRow[];
    expect(rows.map((row) => row.name)).toEqual(['LEDGER_DATABASE_URL', 'LEDGER_DATABASE_URL_2']);
  });

  test('unticking removes only that database\'s references', () => {
    const keep = { ...emptyEnvRow(), name: 'MODE', kind: 'literal' as const };
    const onChange = renderPicker([keep, reference('LEDGER_URL', 'ledger'), reference('SHOP_URL', 'shop')]);
    fireEvent.click(screen.getByLabelText('ledger'));
    expect((onChange.mock.calls[0][0] as EnvRow[]).map((row) => row.name)).toEqual(['MODE', 'SHOP_URL']);
  });

  // EXC-1185: two databases named alike are offered apart, the newer one bound by its id.
  test('tells two databases of one name apart and binds the newer by its id', () => {
    const onChange = vi.fn();
    render(<AppDatabasesPicker databases={['app', 'proj-2']} firstDatabase="app"
      shared={{ app: { name: 'shop', databaseName: 'app' }, 'proj-2': { name: 'Order events', databaseName: 'app' } }}
      rows={[reference('DATABASE_URL', 'app')]} onChange={onChange} />);
    expect(screen.getByLabelText('shop (app)')).toBeChecked();
    fireEvent.click(screen.getByLabelText('Order events (app)'));
    const rows = onChange.mock.calls[0][0] as EnvRow[];
    expect(rows[1]).toMatchObject({ name: 'ORDER_EVENTS_DATABASE_URL', source: 'proj-2' });
  });
});
